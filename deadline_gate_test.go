package main

import (
	"context"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"math/big"
	"sync/atomic"
	"testing"
	"time"
)

// Only a loopback fixture and disposable keys; never use a live endpoint.
func TestEntrySubmissionDeadline(t *testing.T) {
	for _, mode := range []string{"expired", "expires-during-estimate", "in-window-control"} {
		t.Run(mode, func(t *testing.T) {
			e := freshLocal(t).e
			m, err := e.master()
			if err != nil {
				t.Fatal(err)
			}
			team := common.HexToAddress("0x9081")
			e.team = team.Hex()
			var as []common.Address
			for i := range 24 {
				as = append(as, common.BigToAddress(big.NewInt(int64(20000+i))))
			}
			var broadcasts, estimates atomic.Int32
			var cutoff time.Time
			srv := testRPC(t, func(x readMsg) any {
				switch x.Method {
				case "eth_chainId":
					return hexutil.EncodeUint64(chainID)
				case "eth_gasPrice":
					return hexutil.EncodeUint64(12e9)
				case "eth_getTransactionCount":
					return "0x0"
				case "eth_estimateGas":
					estimates.Add(1)
					if mode == "expires-during-estimate" {
						time.Sleep(time.Until(cutoff.Add(50 * time.Millisecond)))
					}
					return hexutil.EncodeUint64(250000)
				case "eth_getBalance":
					return hexutil.EncodeBig(big18(10))
				case "eth_sendRawTransaction":
					broadcasts.Add(1)
					return common.Hash{}
				default:
					t.Errorf("unexpected RPC %s", x.Method)
					return nil
				}
			})
			defer srv.Close()
			e.ch = NewChain([]string{srv.URL}, chainID)
			e.g = NewGame(e.ch)
			deadline := time.Now().Unix() - 1
			if mode != "expired" {
				deadline = time.Now().Unix() + 5
			}
			cutoff = time.Unix(deadline, 0).Add(-3 * time.Second)
			payload := encode(selector("join24(address[],uint256,uint256,uint256)"), wordUint64(128), wordUint64(8), wordUint64(0), wordUint64(uint64(deadline)), teamSeats(as))
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			_, err = e.teamTx(ctx, m, &team, payload, nil)
			if mode == "in-window-control" {
				if broadcasts.Load() != 1 {
					t.Fatal("valid control never reached send")
				}
				return
			}
			if err == nil || broadcasts.Load() != 0 || mode == "expires-during-estimate" && estimates.Load() == 0 {
				t.Fatalf("deadline bypass: rpc estimates=%d sends=%d err=%v", estimates.Load(), broadcasts.Load(), err)
			}
		})
	}
}
