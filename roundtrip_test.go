package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"math/big"

	"sync"
	"testing"
	"time"
)

// Offline only. Random ephemeral accounts, localhost RPC, no external fallback.
func TestLocalPreviewToRound(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	seats := e.v.Meta()
	player := common.HexToAddress(seats[1].Address)
	var mu sync.Mutex
	games, joins := int64(0), 0
	var receipts = make(map[common.Hash]*types.Receipt)
	handle := func(in readMsg) any {
		mu.Lock()
		defer mu.Unlock()
		var out any = "0x0"
		switch in.Method {
		case "eth_chainId":
			out = hexutil.EncodeUint64(chainID)
		case "eth_getBalance":
			out = "0xde0b6b3a7640000"
		case "eth_getBlockByNumber":
			out = snapshotBlock{Number: 10, Hash: common.HexToHash("0xab")}
		case "eth_blockNumber":
			out = "0xa"
		case "eth_getCode":
			var id common.Address
			json.Unmarshal(in.Params[0], &id)
			out = "0x"
			if id == Arena || id == FT {
				out = "0x01"
			}
		case "eth_gasPrice":
			out = "0x2cb417800"
		case "eth_estimateGas":
			out = "0x493e0"
		case "eth_getTransactionCount":
			out = hexutil.EncodeUint64(uint64(joins))
		case "eth_call":
			var q struct{ Data, Input string }
			json.Unmarshal(in.Params[0], &q)
			if q.Data == "" {
				q.Data = q.Input
			}
			b := common.FromHex(q.Data)
			if len(b) < 4 {
				t.Error("missing call")
				return nil
			}
			value := big.NewInt(0)
			switch string(b[:4]) {
			case string(selEntryFee), string(selFTAllowance):
				value = entryFee
			case string(selFTBalanceOf):
				value = big18(1000)
			case string(selGetStamina):
				value = big.NewInt(12 - games)
			case string(selGamesOnDay):
				value = big.NewInt(games)
			}
			out = hexutil.Encode(wordUint(value))
		case "eth_sendRawTransaction":
			var raw string
			json.Unmarshal(in.Params[0], &raw)
			var tx types.Transaction
			if err := tx.UnmarshalBinary(common.FromHex(raw)); err != nil {
				t.Error(err)
				return nil
			}
			from, err := types.Sender(types.NewEIP155Signer(big.NewInt(chainID)), &tx)
			if err != nil || from != player || tx.To() == nil || *tx.To() != Arena || !bytes.Equal(tx.Data(), selJoinGame) || tx.Value().Sign() != 0 {
				t.Error("unexpected action")
				return nil
			}
			joins++
			games++
			out = tx.Hash()
			receipts[tx.Hash()] = &types.Receipt{Status: 1, TxHash: tx.Hash(), BlockNumber: big.NewInt(1), Logs: []*types.Log{}, GasUsed: 101010, CumulativeGasUsed: 101010}
		case "eth_getTransactionReceipt":
			var h common.Hash
			json.Unmarshal(in.Params[0], &h)
			out = receipts[h]
		default:
			t.Errorf("unexpected RPC %s", in.Method)
		}
		return out
	}
	srv := testRPC(t, handle)
	defer srv.Close()
	peer := testRPC(t, func(in readMsg) any {
		if in.Method == "eth_sendRawTransaction" {
			t.Error("sent to witness")
			return nil
		}
		return handle(in)
	})
	defer peer.Close()
	e.ch = NewChain([]string{srv.URL, peer.URL}, chainID)
	e.ch.managed = true
	e.g = NewGame(e.ch)
	e.g.day0 = big.NewInt(1)
	e.ready = true
	e.snap = Snapshot{Ready: true, Fee: 90, Updated: time.Now().Unix(), Seats: []SeatView{{SeatMeta: seats[1], Stamina: 12, DAI: 1, FT: 1000}}}
	e.refreshMu.Lock()
	defer e.refreshMu.Unlock()
	q := fmt.Sprintf(`{"action":"rotate","addrs":["%s"],"rounds":2,"size":1,"mode":"flexible","autoClaim":true}`, player.Hex())
	if r := hit(s, "preview", q); r.Code != 200 || s.pending.Total != 2 {
		t.Fatal(r.Code)
	}
	body := fmt.Sprintf(`{"ticket":%q,"password":%q}`, s.pending.Ticket, t.Name())
	if r := hit(s, "execute", body); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
	defer cancel()
	for e.Job() != nil {
		select {
		case <-ctx.Done():
			e.Stop()
			t.Fatal("job timeout")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if r := hit(s, "execute", body); r.Code != 400 {
		t.Fatal("replay accepted")
	}
	mu.Lock()
	defer mu.Unlock()
	if joins != 2 || games != 2 || len(receipts) != 2 {
		t.Fatalf("got %d joins, %d games, %d receipts", joins, games, len(receipts))
	}
	v := NewVault(e.v.path)
	if err := v.Unlock(t.Name()); err != nil || v.secrets.Used.FT != whole(180).String() {
		t.Fatal("daily reservation did not survive reload")
	}
	t.Log("local only: two nodes, exact sender, target and 2 distinct receipts; reused ticket denied")
}
