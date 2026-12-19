package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	"log"
	"math/big"
	"sync"
	"time"
)

func (e *Engine) executePlan(p deskPlan) error {
	if e.ch.readOnly {
		return errors.New("只读模式禁止启动交易任务")
	}
	if !p.confirmed || p.paused() {
		return errors.New("缺少本次密码确认")
	}
	e.v.mu.Lock()
	fresh := e.v.current()
	e.v.mu.Unlock()
	if fresh != nil {
		return fresh
	}
	if p.day != time.Now().Unix()/86400 {
		return errors.New("日期变更，请重新预览")
	}
	m, err := e.master()
	if err != nil || m.Address != common.HexToAddress(p.Master) {
		return errors.New("主号不符，请重新预览")
	}
	ws, err := e.wallets(p.Addrs)
	if err != nil {
		return err
	}
	for _, msg := range p.Skips {
		log.Print("跳过 · ", msg)
	}
	return e.runJob(p.Title, p.Total, p.cleanup(), func(ctx context.Context, j *Job) error {
		ctx = context.WithValue(ctx, scopeKey{}, scopeFor(e, p))
		switch p.query.Action {
		case "deploy", "enroll", "drop", "delegate", "revoke", "teamPlay", "clearTeam":
			return e.teamWork(ctx, j, p, ws, m)
		case "play", "rotate":
			if p.strict24() {
				return e.teamWork(ctx, j, p, ws, m)
			}
			return e.runGroups(ctx, j, p, ws, m)
		}
		for i, w := range ws {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := e.operate(ctx, p.query, m, w, i); err != nil {
				return fmt.Errorf("%s · %w，停止后续操作", short(w.Address), err)
			}
			e.progress(j, i+1, short(w.Address))
			log.Printf("%s · %d/%d · %s", p.Title, i+1, p.Total, short(w.Address))
		}
		return ctx.Err()
	})
}
func (g *Game) move(ctx context.Context, from *Wallet, to common.Address, token common.Address, amount *big.Int) error {
	if amount == nil || amount.Sign() <= 0 || to == from.Address || to == (common.Address{}) || token != FT && token != DAI {
		return errors.New("转账参数不合法")
	}
	data := encode(selFTTransfer, wordAddr(to), wordUint(amount))
	result, err := g.ch.CallFrom(ctx, from.Address, token, data)
	if err != nil || len(result) != 32 || decUint(result, 0).Cmp(big.NewInt(1)) != 0 {
		return fmt.Errorf("转账模拟未通过，请检查余额或授权：%v", err)
	}
	ok, _, msg := g.sendCall(ctx, from, token, data)
	symbol := "FT"
	if token == DAI {
		symbol = "DAI"
	}
	log.Printf("%s → %s %.6f %s · %s", short(from.Address), short(to), ftf(amount), symbol, msg)
	if !ok {
		return errors.New("转账未确认，请先核对交易")
	}
	return nil
}
func (g *Game) collect(ctx context.Context, m, w *Wallet, ft, gas bool) error {
	if w.Address == m.Address {
		return nil
	}
	if ft {
		amount := g.ftBalance(ctx, w.Address)
		if amount == nil {
			return errors.New("获取 FT 余额失败")
		}
		if amount.Sign() > 0 {
			if err := g.move(ctx, w, m.Address, FT, amount); err != nil {
				return err
			}
		}
	}
	if gas {
		g.ch.refreshGasPrice(ctx)
		bal, err := g.ch.BalanceAt(ctx, w.Address)
		if err != nil || bal == nil {
			return errors.New("DAI 余额读取失败")
		}
		erc, err := g.callUint(ctx, DAI, encode(selDAIBalanceOf, wordAddr(w.Address)))
		if err != nil {
			return err
		}
		if erc.Cmp(bal) < 0 {
			bal = erc
		}
		reserve := new(big.Int).Add(big18(.03), new(big.Int).Mul(big.NewInt(300000), g.ch.GasPrice()))
		n := new(big.Int).Sub(bal, reserve)
		if n.Sign() > 0 {
			return g.move(ctx, w, m.Address, DAI, n)
		}
	}
	return ctx.Err()
}
func (e *Engine) operate(ctx context.Context, q addrReq, m, w *Wallet, i int) error {
	g := e.g
	addr := w.Address
	switch q.Action {
	case "clearArena":
		return g.clearArena(ctx, w)
	case "transfer":
		v, err := toWei(q.Amount)
		if err != nil {
			return err
		}
		return g.move(ctx, m, addr, FT, v)
	case "fund":
		for _, part := range []struct {
			coin   common.Address
			target float64
		}{{FT, q.FT}, {DAI, q.Gas}} {
			if part.target == 0 {
				continue
			}
			bal, err := g.callUint(ctx, part.coin, encode(selFTBalanceOf, wordAddr(addr)))
			if err != nil {
				return err
			}
			if part.coin == DAI {
				native, x := e.ch.BalanceAt(ctx, addr)
				if x != nil || native == nil || native.Cmp(bal) != 0 {
					return errors.New("DAI 余额不一致或未知，未补款")
				}
			}
			need := new(big.Int).Sub(big18(part.target), bal)
			if need.Sign() > 0 {
				if err := g.move(ctx, m, addr, part.coin, need); err != nil {
					return err
				}
			}
		}
		return ctx.Err()
	case "claim", "harvest":
		if !g.tryClaims(ctx, w, false) {
			return errors.New("领取未确认")
		}
		return g.collect(ctx, m, w, q.Action == "harvest", false)
	case "sweep":
		return g.collect(ctx, m, w, q.SweepFT, q.SweepGas)
	case "bind", "prepare", "approve":
		if q.Action != "approve" && addr != m.Address {
			cur, err := g.masterOf(ctx, addr)
			if err != nil {
				return err
			}
			if cur == (common.Address{}) {
				sect := uint64((q.SectStart + i) % 24)
				if !g.canBind(ctx, addr, sect, m.Address) {
					return errors.New("该号当前不可拜师")
				}
				ok, msg := g.bindSect(ctx, w, sect, m.Address)
				log.Printf("拜师 · %s · %s", short(addr), msg)
				if !ok {
					return errors.New("拜师未确认")
				}
			} else {
				log.Printf("%s 已拜师，跳过绑定", short(addr))
			}
		}
		if q.Action != "bind" && !g.approveFT(ctx, w, entryFee) {
			return errors.New("授权未确认")
		}
		return ctx.Err()
	}
	return errors.New("未知任务")
}

// Each pass visits each selected account at most once. Counts are hard ceilings,
// not a request to retry an ambiguous submission. Keep the master nonce serial.
func (e *Engine) runGroups(parent context.Context, j *Job, p deskPlan, ws []*Wallet, m *Wallet) error {
	if p.query.Mode != "flexible" || p.query.Action != "play" && p.query.Action != "rotate" {
		return errors.New("拒绝将等齐打降级为逐号交易")
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	q := p.query
	g := e.g
	day := g.GameDay()
	var mu, masterMu sync.Mutex
	done := make([]int, len(ws))
	stopped := make([]bool, len(ws))
	floor := make([]uint64, len(ws))
	total, failed := 0, 0
	var masterFailure error
	withMaster := func(f func() bool) bool {
		masterMu.Lock()
		defer masterMu.Unlock()
		if ctx.Err() != nil {
			return false
		}
		if !f() {
			masterFailure = errors.New("主号交易未确认，整批停止")
			cancel()
			return false
		}
		return true
	}
	err := p.passes(ctx, q.Size, func(pass int, ids []int) error {
		if p.day != time.Now().Unix()/86400 {
			return errors.New("已跨日，停止")
		}
		log.Printf("轮次 %d · 本组 %d 号 · 已完成 %d/%d", pass, len(ids), total, p.Total)
		var wg sync.WaitGroup
		for _, i := range ids {
			if stopped[i] {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				w := ws[i]
				addr := w.Address
				ctx := context.WithValue(ctx, gasRoundKey{}, gasRound{who: addr, pass: pass})
				primary := *g
				primary.funding = &roundAccount{day: p.day, who: m.Address}
				account := &roundAccount{who: addr, master: m, source: &primary, day: p.day, requireFull: q.TopUp && addr != m.Address}
				serialize := func(f func() error) error {
					var cause error
					ok := withMaster(func() bool { cause = f(); return cause == nil })
					if !ok {
						if cause != nil {
							log.Printf("补差暂停：%v", cause)
							return cause
						}
						return errors.New("主号操作已停止")
					}
					return nil
				}
				if q.AutoGas && addr != m.Address {
					account.pay = serialize
				}
				local := *g
				local.funding = account
				g := &local
				tag := short(addr)
				before := done[i]
				ceiling := uint64(12)
				if q.Action == "rotate" {
					ceiling = uint64(q.Rounds)
				}
				a := auto24{timeout: 15 * time.Minute, interval: 700 * time.Millisecond,
					read: func(c context.Context) (*PlayerState, error) {
						st, err := g.entryState(c, addr, day)
						if err != nil {
							return nil, err
						}
						if st.GamesToday == nil || st.GamesToday.Uint64() < floor[i] {
							return nil, errors.New("等待最新战绩")
						}
						if st.GamesToday.Uint64() >= ceiling {
							st.Stamina = big.NewInt(0)
						}
						if q.Action == "play" && q.Rounds == 1 && q.Mode == "flexible" && st.InQueue {
							st.InQueue = false
							st.Stamina = big.NewInt(0)
						}
						return st, nil
					},
					enter: func(st *PlayerState) bool {
						fee, err := g.EntryFee(ctx)
						if err != nil || fee == nil || fee.Sign() <= 0 || fee.Cmp(entryFee) > 0 || st.ArenaCredit == nil || st.FTBalance == nil || day.Cmp(g.GameDay()) != 0 {
							return false
						}
						if !entryGrantOK(st.FTAllowance, fee, st.ArenaCredit) {
							log.Print("擂台授权未知、过高或非零但不足，未补款；请先核实并清零异常额度")
							return false
						}
						floor[i] = st.GamesToday.Uint64() + 1
						if account.requireFull && st.FTBalance.Cmp(entryFee) < 0 {
							if _, x := g.ch.livePrice(ctx); x != nil {
								log.Print(x)
								return false
							}
							if err := account.fillFT(ctx, fee, st, serialize); err != nil {
								return false
							}
						}
						send := func() bool { return day.Cmp(g.GameDay()) == 0 && g.tryEnter(ctx, w, st, fee, false) }
						if addr == m.Address {
							return withMaster(send)
						}
						return send()
					},
					check: func(c context.Context) (bool, uint64, error) { return g.fastStatus(c, addr, day) },
					progress: func(_ int) {
						mu.Lock()
						defer mu.Unlock()
						done[i]++
						total++
						msg := fmt.Sprintf("%s 已确认 %d/%d", tag, done[i], p.Counts[i])
						log.Print(msg)
						e.progress(j, total, msg)
					},
					claim: func() bool {
						if !q.AutoClaim || done[i]%6 != 0 && done[i] < p.Counts[i] {
							return true
						}
						fn := func() bool { return g.tryClaims(ctx, w, false) }
						if addr == m.Address {
							return withMaster(fn)
						}
						return fn()
					}}
				err := a.play(ctx, 1)
				if err == nil && done[i] == before {
					stopped[i] = true
					log.Printf("%s 达标、占位或无体力，跳过", tag)
				}
				if err == nil && done[i] > before && done[i] == p.Counts[i] && q.AutoSweep {
					err = g.collect(ctx, m, w, true, false)
				}
				if err != nil {
					stopped[i] = true
					mu.Lock()
					failed++
					mu.Unlock()
					log.Printf("%s 暂停：%v", tag, err)
				}
			}()
		}
		wg.Wait()
		if masterFailure != nil {
			return masterFailure
		}
		return ctx.Err()
	})
	if err != nil {
		return err
	}
	log.Printf("已确认 %d/%d 场", total, p.Total)
	if failed > 0 {
		return fmt.Errorf("%d 个账号中途暂停，请检查日志", failed)
	}
	return ctx.Err()
}
