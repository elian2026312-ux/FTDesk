package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"math/big"
	"strings"
	"testing"
	"time"
)

func TestOneGroupOneLog(t *testing.T) {
	for _, mode := range []string{
		"fork-same", "fork-higher-before", "fork-higher-after", "fork-higher-proof",
		"head-advanced", "ok", "review-revoke", "review-drop", "review-order", "review-height", "review-anchor", "block-changed", "master-now-delegated", "team-now-changed", "same-block-ok", "late-approval", "late-join", "no-open", "foreign", "wrong-block", "twice", "mixed", "other-team", "uncertain", "never-empty", "legacy", "reorg", "partial", "no-settle", "two-rounds", "prior-allowance", "clear", "stale-window", "stale-after-approval", "stale-at-sign", "changed-funds", "settle-gone", "settle-reorg", "settle-removed", "settle-swapped", "settle-orphan", "settle-once-missing",
	} {
		t.Run(mode, func(t *testing.T) {
			s := freshLocal(t)
			e := s.e
			m, _ := e.master()
			team := common.HexToAddress("0x9081")
			e.team = team.Hex()
			a := readArtifact()
			if mode == "legacy" {
				a = parseArtifact(legacyArtifact)
			}
			code := common.FromHex(a.Code)
			for _, i := range a.Owner {
				copy(code[i:i+32], wordAddr(m.Address))
			}
			for _, i := range a.Implementation {
				copy(code[i:i+32], wordAddr(team))
			}
			q, ms, sn := roundFixture(24)
			ms[0].Address = m.Address.Hex()
			q.Mode = "together"
			q.Rounds = 1
			if strings.HasPrefix(mode, "stale-") {
				q.Action = "rotate"
			}
			if mode == "two-rounds" {
				q.Rounds = 2
			}
			if mode == "clear" {
				q = addrReq{Action: "clearTeam"}
			}
			var as []common.Address
			var ws []*Wallet
			for i, r := range sn.Seats {
				sn.Seats[i].Delegation = team.Hex()
				sn.Seats[i].Enrolled = true
				sn.Seats[i].RosterKnown = true
				addr := common.HexToAddress(r.Address)
				as = append(as, addr)
				ws = append(ws, &Wallet{Address: addr})
			}
			if mode == "clear" {
				ws = []*Wallet{m}
			}
			started := crypto.Keccak256Hash([]byte("GameStarted(uint256,address[])"))
			settled := crypto.Keccak256Hash([]byte("GameSettled(uint256)"))
			var sent, joined, emptyReads, proofs, postCheck int
			var endWindow context.CancelFunc
			var floating, headers int
			advanced := false
			var scores int
			forkSeen := false
			next := common.HexToHash("0x2235")
			estimatedJoin := false
			var receipt *types.Receipt
			block := common.HexToHash("0x9102")
			var allow = big.NewInt(0)
			if mode == "prior-allowance" || mode == "clear" {
				allow = big18(9999)
			}
			srv := testRPC(t, func(x readMsg) any {
				switch x.Method {
				case "eth_chainId":
					return hexutil.EncodeUint64(chainID)
				case "eth_getCode":
					var addr common.Address
					json.Unmarshal(x.Params[0], &addr)
					if mode == "head-advanced" && emptyReads > 0 && addr == as[0] {
						// H remains canonical; the last seat loses its delegation at H+1.
						advanced = true
					}
					if advanced && addr == as[23] && (string(x.Params[1]) == `"latest"` || strings.Contains(string(x.Params[1]), next.Hex())) {
						return "0x"
					}
					if mode == "master-now-delegated" && addr == m.Address && emptyReads > 0 {
						return hexutil.Encode(types.AddressToDelegation(team))
					}
					if mode == "team-now-changed" && addr == team && emptyReads > 0 {
						return "0x"
					}
					if addr == m.Address {
						return "0x"
					}
					if addr == team {
						return hexutil.Encode(code)
					}
					if mode == "review-revoke" && addr == as[23] && emptyReads > 0 {
						return "0x"
					}
					if mode == "other-team" && addr == as[3] {
						return "0x"
					}
					return hexutil.Encode(types.AddressToDelegation(team))
				case "eth_call":
					_, d := callParts(x)
					n := big.NewInt(0)
					switch string(d[:4]) {
					case string(selCurrentGame):
						n = big.NewInt(int64(10 + joined))
					case string(selWaitingCount):
						emptyReads++
						if mode == "never-empty" || mode == "ok" && emptyReads == 1 {
							n = big.NewInt(1)
						}
					case string(selEntryFee):
						n = entryFee
					case string(selGamesOnDay):
						if proofs == 1 {
							scores++
						}
						if joined == 0 && string(x.Params[1]) == `"latest"` {
							floating++
						}
						n = big.NewInt(int64(joined))
						if joined == 0 && decAddr(d[4:], 0) == as[23] && (mode == "stale-window" && emptyReads > 0 || mode == "stale-after-approval" && sent > 0 || mode == "stale-at-sign" && estimatedJoin) {
							n = big.NewInt(1)
						}
						if mode == "partial" && joined > 0 && decAddr(d[4:], 0) == as[23] {
							n = big.NewInt(0)
						}
					case string(selGetStamina):
						n = big.NewInt(12)
					case string(selFTAllowance):
						n = allow
					case string(selFTBalanceOf):
						n = big18(40)
						if mode == "changed-funds" && estimatedJoin && decAddr(d[4:], 0) == as[19] {
							n = big18(60)
						}
						if decAddr(d[4:], 0) == m.Address {
							n = big18(10000)
						}
					case string(selector("member(address)")):
						n = big.NewInt(1)
						if mode == "review-drop" && emptyReads > 0 && decAddr(d[4:], 0) == as[23] {
							n = big.NewInt(0)
						}
					case string(selFTApprove):
						n = big.NewInt(1)
					}
					return hexutil.Encode(wordUint(n))
				case "eth_blockNumber":
					if advanced {
						return "0x71"
					}
					return "0x70"
				case "eth_getBlockByNumber":
					headers++
					if advanced && (string(x.Params[0]) == `"latest"` || string(x.Params[0]) == `"0x71"`) {
						if mode == "fork-higher-proof" && proofs == 2 {
							forkSeen = true
							return map[string]any{"number": "0x71", "hash": common.HexToHash("0x3344")}
						}
						return map[string]any{"number": "0x71", "hash": next}
					}
					if mode == "block-changed" && headers == 2 {
						return map[string]any{"number": "0x70", "hash": block}
					}
					if (mode == "review-order" || mode == "same-block-ok") && string(x.Params[0]) == `"0x6e"` {
						return map[string]any{"number": "0x6e", "hash": block}
					}
					if string(x.Params[0]) != `"0x70"` && string(x.Params[0]) != `"latest"` {
						t.Error("must read by settlement height")
					}
					h := common.HexToHash("0x2233")
					// Observed A, contradictory B only during score reads, then A again.
					if proofs == 1 && (mode == "fork-same" || mode == "fork-higher-before" && scores == 0 || mode == "fork-higher-after" && scores > 0) {
						forkSeen = true
						h = common.HexToHash("0x2234")
					}
					if mode == "settle-orphan" && proofs == 2 {
						if string(x.Params[0]) != `"0x70"` {
							t.Error("proof must use settlement height")
						}
						h = common.HexToHash("0x2234")
					}
					return map[string]any{"number": "0x70", "hash": h}
				case "eth_getBalance":
					return hexutil.EncodeBig(big18(10))
				case "eth_gasPrice":
					return hexutil.EncodeUint64(12e9)
				case "eth_estimateGas":
					if to, _ := callParts(x); to == team {
						estimatedJoin = true
						if mode == "review-drop" || mode == "review-revoke" {
							return "0x0"
						}
					}
					return hexutil.EncodeUint64(250000)
				case "eth_getTransactionCount":
					return hexutil.EncodeUint64(uint64(sent))
				case "eth_sendRawTransaction":
					var h string
					json.Unmarshal(x.Params[0], &h)
					var tx types.Transaction
					if tx.UnmarshalBinary(common.FromHex(h)) != nil {
						t.Error("decode")
						return "0x"
					}
					from, err := types.Sender(types.NewEIP155Signer(big.NewInt(chainID)), &tx)
					if err != nil || from != m.Address || tx.Value().Sign() != 0 {
						t.Error("must use master only")
					}
					sent++
					d := tx.Data()
					logs := []*types.Log{}
					if *tx.To() == FT {
						if string(d[:4]) != string(selFTApprove) || decAddr(d[4:], 0) != team {
							t.Error("scope")
						}
						allow = decUint(d[4:], 1)
						if mode == "clear" {
							if allow.Sign() != 0 {
								t.Error("not cleared")
							}
						} else if allow.Cmp(big18(1200)) != 0 {
							t.Error("wrong approval")
						}
					} else if *tx.To() == team {
						if string(d[:4]) != string(selector("join24(address[],uint256,uint256,uint256)")) || decUint(d[4:], 0).Uint64() != 128 || decUint(d[4:], 1).Uint64() != uint64(10+joined) || decUint(d[4:], 2).Cmp(big18(1200)) != 0 || decUint(d[4:], 3).Int64() < time.Now().Unix() || string(d[132:]) != string(teamSeats(as)) {
							t.Error("wrong join")
						}
						joined++
						allow = big.NewInt(0)
						ev := &types.Log{Address: Arena, BlockNumber: 110, TxHash: tx.Hash(), BlockHash: block, Topics: []common.Hash{started, common.BigToHash(big.NewInt(int64(10 + joined)))}, Data: encode(wordUint64(32), teamSeats(as))}
						switch mode {
						case "foreign":
							ev.Address = team
						case "wrong-block":
							ev.BlockNumber++
						case "twice":
							logs = append(logs, ev)
						case "mixed":
							copy(ev.Data[64:], wordAddr(m.Address))
						case "uncertain":
							return common.Hash{}
						}
						if mode != "no-open" {
							if mode == "review-order" {
								ev.TxIndex = 2
								ev.Index = 5
							}
							logs = append(logs, ev)
						}
					} else {
						t.Error("non-atomic payment")
					}
					receipt = &types.Receipt{Status: 1, TxHash: tx.Hash(), BlockNumber: big.NewInt(110), BlockHash: block, Logs: logs, GasUsed: 150000, CumulativeGasUsed: 150000}
					if mode == "review-order" && len(logs) > 0 {
						receipt.TransactionIndex = 2
					}
					postCheck = 0
					return tx.Hash()
				case "eth_getTransactionReceipt":
					postCheck++
					if postCheck == 1 && (mode == "late-approval" && joined == 0 || mode == "late-join" && joined > 0) {
						endWindow()
						time.Sleep(50 * time.Millisecond)
					}
					if postCheck >= 2 && mode == "reorg" {
						receipt.BlockHash = common.HexToHash("0x1234")
					}
					return receipt
				case "eth_getLogs":
					proofs++
					if strings.HasPrefix(mode, "fork-higher-") {
						advanced = true
					}
					// A later healthy-looking endpoint must not mask a valid conflicting read.
					if mode == "no-settle" || mode == "settle-once-missing" && proofs == 2 {
						return []*types.Log{}
					}
					event := &types.Log{Address: Arena, BlockNumber: 112, BlockHash: common.HexToHash("0x2233"), TxHash: common.HexToHash("0x36"), Topics: []common.Hash{settled, common.BigToHash(big.NewInt(int64(10 + joined)))}, Data: []byte{}}
					if mode == "same-block-ok" {
						event.BlockNumber = 110
						event.BlockHash = block
						event.TxIndex = 1
						event.Index = 1
					}
					if mode == "review-order" {
						event.BlockNumber = 110
						event.BlockHash = block
						event.TxIndex = 1
						event.Index = 4
					}
					if proofs > 1 {
						switch mode {
						case "settle-gone":
							return []*types.Log{}
						case "settle-reorg":
							event.BlockHash = common.HexToHash("0x55")
						case "settle-removed":
							event.Removed = true
						case "settle-swapped":
							event.TxHash = common.HexToHash("0x37")
						}
					}
					return []*types.Log{event}
				}
				t.Error(x.Method)
				return "0x0"
			})
			defer srv.Close()
			e.ch = NewChain([]string{srv.URL}, chainID)
			e.g = NewGame(e.ch)
			e.g.day0 = big.NewInt(1)
			e.g.ledger.Banner = Registry
			e.ready = true
			p, err := planFor(q, ms, sn, Settings{})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
			defer cancel()
			j := &Job{}
			if mode == "never-empty" || mode == "partial" || mode == "no-settle" {
				time.AfterFunc(300*time.Millisecond, cancel)
			}
			err = e.teamPreview(ctx, &p)
			if err == nil && p.Team != team.Hex() {
				t.Error("strict mode bypassed preview")
				return
			}
			if err == nil {
				if strings.HasPrefix(mode, "late-") {
					var window context.Context
					window, endWindow = context.WithCancel(ctx)
					defer endWindow()
					_, _, err = e.submitUntil(ctx, window, p, as, m, team, big18(1200), make([]uint64, 24))
				} else {
					err = e.teamWork(ctx, j, p, ws, m)
				}
			}
			srv.Close()
			switch mode {
			case "fork-same", "fork-higher-before", "fork-higher-after", "fork-higher-proof":
				wantProofs, wantScores := 1, 0
				if mode == "fork-higher-after" || mode == "fork-higher-proof" {
					wantScores = 24
				}
				if mode == "fork-higher-proof" {
					wantProofs = 2
				}
				if err == nil || !forkSeen || proofs != wantProofs || scores != wantScores || sent != 2 || joined != 1 || j.Done != 0 {
					t.Errorf("cross-fork scores: conflict=%v proofs=%d scores=%d sent=%d done=%d err=%v", forkSeen, proofs, scores, sent, j.Done, err)
				}
			case "late-approval":
				if sent != 1 || joined != 0 || postCheck != 1 || !errors.Is(err, context.Canceled) {
					t.Errorf("late approval must finish confirmation but never join: sent=%d reads=%d err=%v", sent, postCheck, err)
				}
			case "late-join":
				if sent != 2 || joined != 1 || postCheck != 1 || err != nil {
					t.Errorf("receipt was cut short: sent=%d reads=%d err=%v", sent, postCheck, err)
				}
			case "head-advanced":
				if !advanced || err == nil || sent != 0 || allow.Sign() != 0 || joined != 0 || j.Done != 0 {
					t.Errorf("stale approval: advanced=%v sent=%d allowance=%s joined=%d done=%d err=%v", advanced, sent, allow, joined, j.Done, err)
				}
			case "block-changed":
				if err == nil || sent != 0 || headers < 2 {
					t.Error("snapshot reorg ignored", err, sent, headers)
				}
			case "review-revoke", "review-drop", "team-now-changed", "master-now-delegated":
				if emptyReads == 0 || err == nil || sent != 0 || allow.Sign() != 0 || joined != 0 || j.Done != 0 {
					t.Errorf("invalid seat after waiting: approvals/sends=%d allowance=%s joined=%d completed=%d", sent, allow, joined, j.Done)
				}
			case "review-order":
				if err == nil || j.Done != 0 || joined != 1 {
					t.Errorf("settlement at 1:4 before opening at 2:5 accepted: proofs=%d completion=%d err=%v", proofs, j.Done, err)
				}
			case "review-height":
				if err != nil || j.Done != 24 || !strings.Contains(j.Note, "112") {
					t.Errorf("open=110 settlement=112 got %q err=%v", j.Note, err)
				}
			case "review-anchor":
				if floating != 0 || err != nil || j.Done != 24 {
					t.Errorf("unanchored pre-join seat counter queries=%d; completion=%d err=%v", floating, j.Done, err)
				}
			case "stale-window", "stale-after-approval", "stale-at-sign", "changed-funds":
				want := 1
				if mode == "stale-window" {
					want = 0
				}
				if err == nil || sent != want || joined != 0 || j.Done != 0 || emptyReads == 0 || ((mode == "stale-at-sign" || mode == "changed-funds") && !estimatedJoin) {
					t.Errorf("stale group: sends=%d joins=%d done=%d estimated=%v err=%v", sent, joined, j.Done, estimatedJoin, err)
				}
			case "settle-gone", "settle-reorg", "settle-removed", "settle-swapped", "settle-orphan", "settle-once-missing":
				if err == nil || proofs != 2 || joined != 1 || sent != 2 || j.Done != 0 || !strings.Contains(err.Error(), "结算") {
					t.Errorf("unverified settlement counted: proofs=%d sent=%d done=%d err=%v", proofs, sent, j.Done, err)
				}
			case "ok", "two-rounds", "same-block-ok":
				if err != nil || sent != 2*q.Rounds || joined != q.Rounds || proofs != 2*q.Rounds || j.Done != p.Total || !strings.Contains(j.Note, "局") {
					t.Error("no exact settlement", sent, joined, proofs, j.Done, j.Note, err)
				}
				if mode == "ok" && emptyReads < 2 {
					t.Error("did not wait")
				}
			case "clear":
				if err != nil || sent != 1 || allow.Sign() != 0 {
					t.Error("cannot clear", err)
				}
			default:
				if err == nil || j.Done != 0 || joined > 1 {
					t.Error("false or repeated", err, joined, j.Done)
				}
				switch mode {
				case "legacy", "other-team", "prior-allowance":
					if sent != 0 {
						t.Error("should not pay")
					}
				case "never-empty":
					if joined > 0 {
						t.Error("not empty")
					}
				default:
					if joined != 1 {
						t.Error("did not reach proof check", err)
					}
				}
			}
		})
	}
}
