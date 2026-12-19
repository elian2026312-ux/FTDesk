package main

import (
	"context"
	"fmt"
	"log"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// GENESIS 是 Registry 里的顶层祖先地址，主号拜它当"师父"占位。
var genesisMaster = common.HexToAddress("0x0000000000000000000000000000000000000001")

const gasPerAccount = "0.85" // 每个小号初始 gas 充值（DAI）

// canBind 预检 Registry.canBind(apprentice, sect, master)，返回 ok。
func (g *Game) canBind(ctx context.Context, apprentice common.Address, sect uint64, master common.Address) bool {
	data := encode(selCanBind, wordAddr(apprentice), wordUint64(sect), wordAddr(master))
	r, err := g.call(ctx, Registry, data)
	if err != nil || len(r) < 32 {
		return false
	}
	return decUint(r, 0).Sign() != 0
}

// bindSect 发 registry.bind(sect, master)。
func (g *Game) bindSect(ctx context.Context, w *Wallet, sect uint64, master common.Address) (bool, string) {
	data := encode(selBind, wordUint64(sect), wordAddr(master))
	ok, _, msg := g.sendCall(ctx, w, Registry, data)
	return ok, msg
}

// fundGas 主号给小号转 DAI 付 gas。Anibis 的 gas 代币是 DAI ERC20，
// 原生 value 转账会被节点拒绝（"Native token not supported"），必须走 ERC20 transfer。
func (g *Game) fundGas(ctx context.Context, from, to *Wallet, amount *big.Int) (bool, string) {
	data := encode(selDAITransfer, wordAddr(to.Address), wordUint(amount))
	ok, _, msg := g.sendCall(ctx, from, DAI, data)
	return ok, msg
}

func (g *Game) masterOf(ctx context.Context, addr common.Address) (common.Address, error) {
	return g.callAddr(ctx, Registry, encode(selMasterOf, wordAddr(addr)))
}

func (g *Game) sectOf(ctx context.Context, addr common.Address) (*big.Int, error) {
	return g.callUint(ctx, Registry, encode(selSectOf, wordAddr(addr)))
}

// runBind 执行拜师流程：
//  1. canBind 预检（小号 sect 1..N 拜 master；master 自己 sect 0 拜 GENESIS）
//  2. gas 不足的小号由 master 转 0.85 DAI
//  3. 逐个 bind 上链
func runBind(ctx context.Context, g *Game, subs []*Wallet, master *Wallet, dryRun bool) {
	type job struct {
		w      *Wallet
		sect   uint64
		master common.Address
		label  string
	}
	// master 自己若已绑定（masterOf != 0）则跳过，只绑小号
	jobs := []job{}
	if m, err := g.masterOf(ctx, master.Address); err != nil || m == (common.Address{}) {
		jobs = append(jobs, job{master, 0, genesisMaster, "master(sect0->GENESIS)"})
	} else {
		log.Printf("master %s 已绑定 master=%s sect 待查，跳过自绑", short(master.Address), short(m))
	}
	for i, s := range subs {
		jobs = append(jobs, job{s, uint64(i + 1), master.Address, fmt.Sprintf("sub%d(sect%d->master)", i+1, i+1)})
	}

	// 1) 预检
	type pending struct {
		j   job
		ok  bool
		rea string
	}
	var todo []pending
	for _, j := range jobs {
		ok := g.canBind(ctx, j.w.Address, j.sect, j.master)
		log.Printf("canBind %s %s -> %v", short(j.w.Address), j.label, ok)
		if ok {
			todo = append(todo, pending{j, true, ""})
		}
	}
	if len(todo) == 0 {
		log.Println("没有可绑定的账号，退出")
		return
	}
	if dryRun {
		for _, p := range todo {
			log.Printf("[dry-run] 将 bind %s sect=%d master=%s", short(p.j.w.Address), p.j.sect, short(p.j.master))
		}
		return
	}

	// 2) 给小号充 gas（跳过 master 自己，它有余额）
	gasAmt := new(big.Int)
	gasAmt.SetString("850000000000000000", 10) // 0.85 DAI
	for _, p := range todo {
		if p.j.w.Address == master.Address {
			continue
		}
		bal, err := g.ch.BalanceAt(ctx, p.j.w.Address)
		if err == nil && bal.Cmp(gasAmt) >= 0 {
			continue
		}
		ok, msg := g.fundGas(ctx, master, p.j.w, gasAmt)
		log.Printf("充值gas %s -> %v %s", short(p.j.w.Address), ok, msg)
		time.Sleep(txDelay)
	}

	// 3) 逐个 bind
	for _, p := range todo {
		// 等充值到账：余额>0 即可（bind 只需 ~0.01 DAI）
		for i := 0; i < 30; i++ {
			bal, err := g.ch.BalanceAt(ctx, p.j.w.Address)
			if err == nil && bal.Sign() > 0 {
				break
			}
			time.Sleep(5 * time.Second)
		}
		ok, msg := g.bindSect(ctx, p.j.w, p.j.sect, p.j.master)
		log.Printf("bind %s sect=%d -> %v %s", short(p.j.w.Address), p.j.sect, ok, msg)
		time.Sleep(txDelay)
	}

	// 4) 复核
	for _, p := range todo {
		m, _ := g.masterOf(ctx, p.j.w.Address)
		s, _ := g.sectOf(ctx, p.j.w.Address)
		log.Printf("复核 %s master=%s sect=%s", short(p.j.w.Address), short(m), s)
	}
}
