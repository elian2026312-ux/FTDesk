package main

import (
	"context"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
	"math/big"
	"sync"
)

// One bounded, read-only RPC batch per address. Missing values are not spendable zeroes.
func (e *Engine) loadSeats(ctx context.Context, ms []SeatMeta, team common.Address) []SeatView {
	rows := make([]SeatView, len(ms))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	day := e.g.GameDay()
	for i, m := range ms {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			a := common.HexToAddress(m.Address)
			wa := wordAddr(a)
			L := e.g.ledger
			v := SeatView{SeatMeta: m, Approved: -1, FT: -1, DAI: -1, Games: -1, Stamina: -1, Claimable: -1, Master: "", Sect: -1, Disciples: -1, Lineage: -1, SectPay: -1, Vest: -1, Mine: -1, Banners: -1, Active: -1, Stipend: -1, Delegation: "?"}
			defer func() { rows[i] = v }()
			var batch []rpc.BatchElem
			var handlers []func([]byte)
			var valid []bool
			request := func(method string, arg any, fn func([]byte)) {
				batch = append(batch, rpc.BatchElem{Method: method, Args: []any{arg, "latest"}, Result: new(string)})
				handlers = append(handlers, fn)
				valid = append(valid, false)
			}
			call := func(to common.Address, sel []byte, fn func(*big.Int), extra ...[]byte) {
				msg := map[string]any{"to": to, "data": hexutil.Bytes(encode(sel, wa, encode(extra...)))}
				if string(sel) == string(selClaimStipend) {
					msg["from"] = a
					msg["data"] = hexutil.Bytes(sel)
				}
				request("eth_call", msg, func(b []byte) {
					if len(b) >= 32 {
						fn(decUint(b, 0))
					}
				})
			}
			call(Arena, selInQueue, func(n *big.Int) { v.InQueue = n.Sign() != 0 })
			call(Arena, selGetStamina, func(n *big.Int) { v.Stamina = bi(n) })
			call(L.Banner, selGamesOnDay, func(n *big.Int) { v.Games = bi(n) }, wordUint(day))
			call(FT, selFTBalanceOf, func(n *big.Int) { v.FT = ftf(n) })
			call(L.Reward, selArenaClaimable, func(n *big.Int) { v.Claimable = ftf(n) })
			call(FT, selFTAllowance, func(n *big.Int) { v.Allowance = n.Cmp(entryFee) >= 0; v.Approved = ftf(n) }, wordAddr(Arena))
			call(Registry, selMasterOf, func(n *big.Int) { v.Master = common.BigToAddress(n).Hex() })
			call(Registry, selSectOf, func(n *big.Int) { v.Sect = bi(n) })
			call(Registry, selApprenticeCt, func(n *big.Int) { v.Disciples = bi(n) })
			call(L.Lineage, selLineageClaimOf, func(n *big.Int) { v.Lineage = ftf(n) })
			call(L.Sect, selSectClaimOf, func(n *big.Int) { v.SectPay = ftf(n) })
			call(Vesting, selVestingClaimable, func(n *big.Int) { v.Vest = ftf(n) })
			call(Views, selPreviewMining, func(n *big.Int) { v.Mine = ftf(n) })
			call(L.Banner, selBannerCount, func(n *big.Int) { v.Banners = bi(n) })
			call(L.Banner, selActiveCount, func(n *big.Int) { v.Active = bi(n) })
			call(L.Stipend, selClaimStipend, func(n *big.Int) { v.Stipend = ftf(n) })
			call(Arena, selHasJoined, func(n *big.Int) { v.HasJoined = n.Sign() != 0 })
			call(Arena, selIsEligible, func(n *big.Int) { v.Eligible = n.Sign() != 0 })
			if team != (common.Address{}) {
				call(team, selector("member(address)"), func(n *big.Int) { v.Enrolled = n.Sign() != 0; v.RosterKnown = true })
			}
			request("eth_getCode", a, func(code []byte) {
				if len(code) == 0 {
					v.Delegation = ""
				} else if to, ok := types.ParseDelegation(code); ok {
					v.Delegation = to.Hex()
				} else {
					v.Delegation = "合约账户"
				}
			})
			request("eth_getBalance", a, func(b []byte) { v.DAI = ftf(new(big.Int).SetBytes(b)) })
			err := e.ch.retry(ctx, func(c context.Context, cl *ethclient.Client) error { return cl.Client().BatchCallContext(c, batch) })
			if err != nil {
				v.Err = "批量读取失败"
				return
			}
			for j, b := range batch {
				if b.Error != nil {
					continue
				}
				raw := *b.Result.(*string)
				if len(raw) < 2 || raw[:2] != "0x" {
					continue
				}
				buf := common.FromHex(raw)
				if b.Method == "eth_call" && len(buf) < 32 {
					continue
				}
				valid[j] = true
				handlers[j](buf)
			}
			for k, ok := range valid[:6] {
				if !ok {
					v.Err = fmt.Sprintf("入场数据不完整 · %s (%v)", []string{"队列", "体力", "今日", "FT", "擂台", "额度"}[k], batch[k].Error)
				}
			}
			if v.DAI < 0 {
				v.Err = "Gas 读取失败"
			}
			_, v.HasKey = e.v.Wallet(a)
		}()
	}
	wg.Wait()
	return rows
}
