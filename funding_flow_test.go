package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type readMsg struct {
	ID     int64
	Method string
	Params []json.RawMessage
}

func testRPC(t *testing.T, fn func(readMsg) any) *httptest.Server {
	var mu sync.Mutex
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var raw json.RawMessage
		if json.NewDecoder(r.Body).Decode(&raw) != nil {
			t.Error("request")
			return
		}
		var req []readMsg
		batch := raw[0] == '['
		if batch {
			json.Unmarshal(raw, &req)
		} else {
			req = make([]readMsg, 1)
			json.Unmarshal(raw, &req[0])
		}
		var results []any
		for _, x := range req {
			results = append(results, map[string]any{"id": x.ID, "jsonrpc": "2.0", "result": fn(x)})
		}
		w.Header().Set("Content-Type", "application/json")
		if batch {
			json.NewEncoder(w).Encode(results)
		} else {
			json.NewEncoder(w).Encode(results[0])
		}
	}))
}
func callParts(x readMsg) (common.Address, []byte) {
	var q struct {
		Data, Input string
		To          common.Address
	}
	json.Unmarshal(x.Params[0], &q)
	if q.Input == "" {
		q.Input = q.Data
	}
	return q.To, common.FromHex(q.Input)
}
func TestTwoRacesWallet90(t *testing.T) {
	for _, mode := range []string{"normal", "funded", "disagree", "stale", "expensive", "missingQuote", "badEstimate", "approve", "partial-grant", "exact-grant", "lower-fee", "above-fee"} {
		t.Run(mode, func(t *testing.T) {
			s := freshLocal(t)
			e := s.e
			ms := e.v.Meta()
			m, _ := e.master()
			player := common.HexToAddress(ms[1].Address)
			w, _ := e.v.Wallet(player)
			var games, nonces, reads uint64
			cash, gas := big18(40), big18(0)
			reward := big18(15)
			fee := entryFee
			if mode == "lower-fee" || mode == "above-fee" {
				fee = big18(80)
				if mode == "above-fee" {
					cash = big18(85)
				}
			}
			allow := big18(90)
			if mode == "partial-grant" {
				allow = new(big.Int).Sub(big18(75), big.NewInt(1))
			}
			if mode == "exact-grant" {
				allow = big18(75)
			}
			if mode == "approve" {
				allow = big18(0)
			}
			if mode == "funded" {
				cash = big18(180)
				gas = big18(.02)
			}
			receipts := map[common.Hash]*types.Receipt{}
			var ft []float64
			var gasSends, approvals int
			srv := testRPC(t, func(x readMsg) any {
				switch x.Method {
				case "eth_chainId":
					return hexutil.EncodeUint64(chainID)
				case "eth_gasPrice":
					if mode == "missingQuote" {
						return "0x0"
					}
					if mode == "expensive" {
						return hexutil.EncodeUint64(130e9)
					}
					return hexutil.EncodeUint64(12e9)
				case "eth_getBalance":
					var a common.Address
					json.Unmarshal(x.Params[0], &a)
					if a == player {
						return hexutil.EncodeBig(gas)
					}
					return hexutil.EncodeBig(big18(1000))
				case "eth_getCode":
					return "0x"
				case "eth_getTransactionCount":
					return hexutil.EncodeUint64(nonces)
				case "eth_estimateGas":
					to, _ := callParts(x)
					if to == Arena && mode == "badEstimate" {
						return "0x0"
					}
					if to == Arena {
						return hexutil.EncodeUint64(300000)
					}
					return hexutil.EncodeUint64(45000)
				case "eth_call":
					reads++
					to, d := callParts(x)
					n := big.NewInt(0)
					switch string(d[:4]) {
					case string(selFTBalanceOf):
						n = cash
						if to == DAI {
							n = gas
							if mode == "disagree" {
								n = big18(1)
							}
						}
						if decAddr(d[4:], 0) == m.Address {
							n = big18(10000)
						}
					case string(selFTTransfer), string(selFTApprove):
						n = big.NewInt(1)
					case string(selEntryFee):
						n = fee
					case string(selFTAllowance):
						n = allow
					case string(selArenaClaimable):
						n = reward
					case string(selGetStamina):
						n = big.NewInt(12)
					case string(selGamesOnDay):
						n = new(big.Int).SetUint64(games)
					}
					return hexutil.Encode(wordUint(n))
				case "eth_sendRawTransaction":
					var raw string
					json.Unmarshal(x.Params[0], &raw)
					var tx types.Transaction
					if tx.UnmarshalBinary(common.FromHex(raw)) != nil {
						t.Error("bad tx")
						return "0x"
					}
					from, err := types.Sender(types.NewEIP155Signer(big.NewInt(chainID)), &tx)
					if err != nil || tx.Value().Sign() != 0 {
						t.Error("signature or value")
					}
					nonces++
					to, d := *tx.To(), tx.Data()
					if from == m.Address {
						if len(d) != 68 || string(d[:4]) != string(selFTTransfer) || decAddr(d[4:], 0) != player {
							t.Error("wrong funding recipient")
							return "0x"
						}
						amt := decUint(d[4:], 1)
						switch to {
						case FT:
							ft = append(ft, ftf(amt))
							if mode != "stale" {
								cash.Add(cash, amt)
							}
						case DAI:
							gas.Add(gas, amt)
							gasSends++
							if gas.Cmp(big18(.01)) > 0 {
								t.Error("too much gas reserve", gas)
							}
						default:
							t.Error("unknown token")
						}
					} else if from == player {
						if gas.Cmp(tx.Cost()) < 0 {
							t.Error("underfunded")
						}
						gas.Sub(gas, new(big.Int).Mul(big.NewInt(42000), tx.GasPrice()))
						if to == FT && string(d[:4]) == string(selFTApprove) {
							allow = decUint(d[4:], 1)
							approvals++
							if decAddr(d[4:], 0) != Arena || allow.Cmp(big18(75)) != 0 {
								t.Error("overapproval")
							}
						} else if to == Arena && string(d[:4]) == string(selJoinWithRew) && decUint(d[4:], 0).Cmp(reward) == 0 {
							if cash.Cmp(entryFee) < 0 {
								t.Error("wallet not full", ftf(cash))
							}
							cash.Sub(cash, new(big.Int).Sub(fee, reward))
							games++
						} else {
							t.Error("wrong join")
						}
					} else {
						t.Error("wrong sender")
					}
					receipts[tx.Hash()] = &types.Receipt{Status: 1, TxHash: tx.Hash(), BlockNumber: big.NewInt(1), Logs: []*types.Log{}, GasUsed: 42000, CumulativeGasUsed: 42000}
					return tx.Hash()
				case "eth_getTransactionReceipt":
					var h common.Hash
					json.Unmarshal(x.Params[0], &h)
					return receipts[h]
				}
				t.Error(x.Method)
				return "0x0"
			})
			defer srv.Close()
			e.ch = NewChain([]string{srv.URL}, chainID)
			e.g = NewGame(e.ch)
			e.g.day0 = big.NewInt(1)
			e.g.ledger.Reward = Registry
			e.ready = true
			var q addrReq
			json.Unmarshal([]byte(`{"action":"play","mode":"flexible","rounds":2,"size":1,"topUp":true,"autoGas":true}`), &q)
			q.Addrs = []string{player.Hex()}
			p, err := planFor(q, ms, Snapshot{Ready: true, Fee: 90, GasGwei: 12, Updated: time.Now().Unix(), Seats: []SeatView{{SeatMeta: ms[1], FT: 40, DAI: 1, Claimable: 15, Stamina: 2}}}, Settings{})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			err = e.runGroups(ctx, &Job{}, p, []*Wallet{w}, m)
			srv.Close()
			if mode == "funded" && reads > 25 {
				t.Error("too many unrelated queries", reads)
			}
			t.Logf("%s: FT=%v, gas transfers=%d, games=%d, approvals=%d, read calls=%d", mode, ft, gasSends, games, approvals, reads)
			switch mode {
			case "lower-fee", "above-fee":
				want := "[50 65]"
				if mode == "above-fee" {
					want = "[5 65]"
				}
				if err != nil || games != 2 || fmt.Sprint(ft) != want || cash.Cmp(big18(25)) != 0 {
					t.Error("wallet target is 90 even if this game's price is lower", err, ft)
				}
			case "partial-grant":
				if err == nil || games != 0 || len(ft) != 0 || gasSends != 0 || approvals != 0 {
					t.Fatal("partial grant must be rejected before any transfer or approval")
				}
			case "normal", "approve", "exact-grant":
				if err != nil || games != 2 || fmt.Sprint(ft) != "[50 75]" || gasSends < 1 || gasSends > 2 || mode == "approve" && approvals != 1 {
					t.Error("wrong topups or games", err)
				}
			case "funded":
				if err != nil || games != 2 || len(ft) != 0 || gasSends != 0 {
					t.Error("unnecessary transfer or failed", err)
				}
			default:
				if err == nil || games != 0 || gasSends != 0 || len(ft) > 1 || strings.Contains(mode, "Quote") && len(ft) > 0 || mode == "expensive" && len(ft) > 0 {
					t.Error("unsafe broadcast", err)
				}
			}
		})
	}
}
func TestNoBlindRebroadcast(t *testing.T) {
	calls := 0
	srv := testRPC(t, func(x readMsg) any {
		if x.Method == "eth_chainId" {
			return hexutil.EncodeUint64(chainID)
		}
		if x.Method == "eth_sendRawTransaction" {
			calls++
			return "0x01"
		}
		t.Error(x.Method)
		return "0x"
	})
	defer srv.Close()
	ch := NewChain([]string{srv.URL}, chainID)
	tx := types.NewTx(&types.LegacyTx{To: &FT, Gas: 21000, GasPrice: big.NewInt(1)})
	err := ch.Send(context.Background(), tx)
	srv.Close()
	if err == nil || calls != 1 {
		t.Errorf("ambiguous response: %v, attempts: %d", err, calls)
	}
}
func TestWebTargetDoesNotStack(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	m, _ := e.master()
	w, _ := e.v.Wallet(common.HexToAddress(e.v.Meta()[1].Address))
	var sent []float64
	var receipt *types.Receipt
	srv := testRPC(t, func(x readMsg) any {
		switch x.Method {
		case "eth_chainId":
			return hexutil.EncodeUint64(chainID)
		case "eth_call":
			_, d := callParts(x)
			if string(d[:4]) == string(selFTTransfer) {
				return hexutil.Encode(wordUint64(1))
			}
			bal := big18(40)
			if len(sent) > 0 {
				bal = big18(90)
			}
			return hexutil.Encode(wordUint(bal))
		case "eth_getBalance":
			return hexutil.EncodeBig(big18(10))
		case "eth_gasPrice":
			return hexutil.EncodeUint64(12e9)
		case "eth_getTransactionCount":
			return hexutil.EncodeUint64(uint64(len(sent)))
		case "eth_estimateGas":
			return hexutil.EncodeUint64(45000)
		case "eth_sendRawTransaction":
			var h string
			json.Unmarshal(x.Params[0], &h)
			var tx types.Transaction
			if tx.UnmarshalBinary(common.FromHex(h)) != nil {
				t.Error("bad tx")
				return "0x"
			}
			sent = append(sent, ftf(decUint(tx.Data()[4:], 1)))
			receipt = &types.Receipt{TxHash: tx.Hash(), BlockNumber: big.NewInt(1), Status: 1, GasUsed: 40000, Logs: []*types.Log{}}
			return tx.Hash()
		case "eth_getTransactionReceipt":
			return receipt
		}
		t.Error(x.Method)
		return nil
	})
	defer srv.Close()
	e.g = NewGame(NewChain([]string{srv.URL}, chainID))
	for i := 0; i < 2; i++ {
		if err := e.operate(context.Background(), addrReq{Action: "fund", FT: 90}, m, w, i); err != nil {
			t.Fatal(err)
		}
	}
	srv.Close()
	if fmt.Sprint(sent) != "[50]" {
		t.Fatal("web overfund", sent)
	}
}
