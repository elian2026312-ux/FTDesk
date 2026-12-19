package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"math/big"
	"strings"
)

// Never call an unverified implementation. A detached recovery may only zero
// the named FT spender, or sign revocation tuples for the exact old target.
func (p deskPlan) detached() bool {
	return (p.query.Action == "clearTeam" || p.query.Action == "revoke") && p.query.Recovery != "" && common.IsHexAddress(p.query.Recovery) && common.HexToAddress(p.query.Recovery) != (common.Address{}) && common.HexToAddress(p.query.Recovery).Hex() == p.Team
}
func (p deskPlan) paused() bool {
	switch p.query.Action {
	case "delegate", "deploy", "enroll":
		return true
	}
	return false
}
func (p deskPlan) cleanup() bool { return p.query.Action == "clearArena" || p.detached() }
func (e *Engine) recoveryPreview(ctx context.Context, p *deskPlan) error {
	if err := e.ch.Dial(ctx); err != nil {
		return err
	}
	m := common.HexToAddress(p.Master)
	t := common.HexToAddress(p.Team)
	if p.detached() {
		if m == t || t == Arena {
			return errors.New("旧队伍地址不合法")
		}
		p.Notes = append(p.Notes, "独立回收：不调用旧队伍，目标由你指定，需核对完整地址。撤销委托、清除队伍及擂台额度相互独立。")
	}
	switch p.query.Action {
	case "clearArena":
		n := 0
		for _, id := range p.Addrs {
			a := common.HexToAddress(id)
			v, x := e.g.allowanceFT(ctx, a)
			if x != nil {
				return errors.New("擂台额度未知，未生成确认单")
			}
			if v.Sign() != 0 {
				n++
				p.Notes = append(p.Notes, fmt.Sprintf("%s：擂台额度 %s 最小单位 → 0", id, v))
			}
		}
		if n == 0 {
			return errors.New("所选擂台额度均为零")
		}
	case "revoke":
		if len(p.Addrs) > 24 {
			return errors.New("单次最多选择 24 号")
		}
		b := prepared7702{plan: *p, accounts: []common.Address{m}}
		for _, id := range p.Addrs {
			b.accounts = append(b.accounts, common.HexToAddress(id))
		}
		states, x := b.read(ctx, e, nil)
		if x != nil {
			return x
		}
		for _, v := range states[1:] {
			if v.delegate != t {
				return errors.New("所选账号并非全部委托给指定地址，请重新选择")
			}
		}
	case "clearTeam":
		v, x := e.teamAllowance(ctx, m, t)
		if x != nil || v.Sign() == 0 {
			return errors.New("主号额度未知或为零")
		}
		p.Notes = append(p.Notes, fmt.Sprintf("主号对 %s 的 FT 额度 %s 最小单位 → 0", p.Team, v))
	default:
		return errScope
	}
	return nil
}
func (g *Game) clearArena(ctx context.Context, w *Wallet) error {
	v, err := g.allowanceFT(ctx, w.Address)
	if err != nil || v.Sign() == 0 {
		return err
	}
	data := encode(selFTApprove, wordAddr(Arena), wordUint(new(big.Int)))
	out, err := g.ch.CallFrom(ctx, w.Address, FT, data)
	if err != nil || len(out) != 32 || decUint(out, 0).Cmp(big.NewInt(1)) != 0 {
		return errors.New("清零模拟未通过")
	}
	ok, _, msg := g.sendCall(ctx, w, FT, data)
	if !ok {
		return fmt.Errorf("清零未确认，请先核实：%s", msg)
	}
	v, err = g.allowanceFT(ctx, w.Address)
	if err != nil || v.Sign() != 0 {
		return errors.New("擂台剩余额度未核实为零，请勿重发")
	}
	return nil
}
func setRecovery(p *deskPlan) error {
	p.query.Recovery = strings.TrimSpace(p.query.Recovery)
	if p.query.Recovery == "" {
		return nil
	}
	p.Team = common.HexToAddress(p.query.Recovery).Hex()
	if !p.detached() {
		return errors.New("独立回收仅接受完整的旧队伍地址")
	}
	return nil
}

// Known on-chain rights must be clear before the local link is dropped.
func (e *Engine) safeToChange(ctx context.Context, detach bool) error {
	if e.v.Locked() {
		return errScope
	}
	if err := e.ch.Dial(ctx); err != nil {
		return err
	}
	var b readSet
	var ids []common.Address
	for _, m := range e.v.Meta() {
		a := common.HexToAddress(m.Address)
		ids = append(ids, a)
		b.add("eth_getCode", a)
		if !detach {
			b.word(FT, selFTAllowance, wordAddr(a), wordAddr(Arena))
		}
		if m.Kind == "master" && e.teamID() != "" {
			b.word(FT, selFTAllowance, wordAddr(a), wordAddr(common.HexToAddress(e.teamID())))
		}
	}
	if len(ids) == 0 {
		return errScope
	}
	if err := b.strictRead(ctx, e.ch, nil); err != nil {
		return err
	}
	if err := e.ch.corroborate(ctx, &b, nil); err != nil {
		return err
	}
	for _, it := range b.items {
		v := *it.Result.(*hexutil.Bytes)
		if it.Method == "eth_getCode" && len(v) != 0 || it.Method == "eth_call" && new(big.Int).SetBytes(v).Sign() != 0 {
			return errors.New("仍有委托或 FT 授权，先处理再变更")
		}
	}
	return ctx.Err()
}
