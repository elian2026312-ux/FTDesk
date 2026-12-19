package main

import (
	"context"
	"github.com/ethereum/go-ethereum/common"
)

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
func (g *Game) masterOf(ctx context.Context, addr common.Address) (common.Address, error) {
	return g.callAddr(ctx, Registry, encode(selMasterOf, wordAddr(addr)))
}
