package main

import (
	"context"
	"github.com/ethereum/go-ethereum/common"
	"log"
)

// Legacy CLI funding has the same wallet target semantics as web auto-fill.
func runFundFT(ctx context.Context, g *Game, subs []*Wallet, master *Wallet, amountFT int64, dryRun bool) {
	if amountFT < 1 || amountFT > entryFeeFT {
		log.Print("单场目标必须在 1–90 FT 之间")
		return
	}
	target := big18(float64(amountFT))
	seen := map[common.Address]bool{}
	for _, s := range subs {
		if ctx.Err() != nil {
			return
		}
		if s.Address == master.Address || seen[s.Address] {
			continue
		}
		seen[s.Address] = true
		b := g.ftBalance(ctx, s.Address)
		if b == nil {
			log.Print("FT 未知，停止补款")
			return
		}
		need := gap(target, b)
		if need.Sign() <= 0 {
			continue
		}
		if dryRun {
			log.Printf("[dry-run] 补 %.8f FT → %s", ftf(need), short(s.Address))
			continue
		}
		if err := g.move(ctx, master, s.Address, FT, need); err != nil {
			log.Print(err)
			return
		}
		if after := g.ftBalance(ctx, s.Address); after == nil || after.Cmp(target) < 0 {
			log.Print("FT 到账未确认，请核查")
			return
		}
	}
}
