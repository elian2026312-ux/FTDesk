package main

import (
	"context"
	"fmt"
	"log"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

var (
	entryFee     = new(big.Int).Mul(big.NewInt(entryFeeFT), big.NewInt(1e18))
	gasFloorJoin = uint64(450_000) // Allow the last seat to open the game; higher simulations still win.
)

const (
	gasFallbackSimple = uint64(150_000)
	txDelay           = 400 * time.Millisecond
)

// gasHeavy 判断是否需要 1.5M gas 保底（与前端 Ue 表一致）。
func gasHeavy(data []byte) bool {
	switch string(data) {
	case string(selJoinGame), string(selClaimMining), string(selClaimStipend):
		return true
	}
	return len(data) == 36 && string(data[:4]) == string(selJoinWithRew)
}

// sendCall 构造 legacy 交易（EIP-155, chainId=6714）并等待 receipt。
func (g *Game) sendCall(ctx context.Context, w *Wallet, to common.Address, data []byte) (bool, uint64, string) {
	return g.sendTx(ctx, w, to, data, big.NewInt(0))
}

func (g *Game) sendTx(ctx context.Context, w *Wallet, to common.Address, data []byte, value *big.Int) (bool, uint64, string) {
	c := g.ch
	if c.readOnly {
		return false, 0, "只读模式禁止签名"
	}
	if _, err := c.scope(ctx); err != nil {
		return false, 0, err.Error()
	}
	gp, err := c.livePrice(ctx)
	if err != nil {
		return false, 0, err.Error()
	}
	nonce, err := c.PendingNonce(ctx, w.Address)
	if err != nil {
		return false, 0, "nonce: " + err.Error()
	}
	floor := gasFallbackSimple
	if gasHeavy(data) {
		floor = gasFloorJoin
	}
	gas := c.EstimateGas(ctx, w.Address, to, data, floor)
	if gas == 0 {
		return false, 0, "Gas 模拟失败，未签名"
	}
	if to == Arena && gasHeavy(data) {
		gas = max(gas, gasFloorJoin)
	}
	if gas > 12000000 {
		return false, 0, "Gas 超出上限"
	}
	if value != nil && value.Sign() > 0 {
		floor = 21000
		if gas < floor {
			gas = floor
		}
	}

	limit := new(big.Int).Mul(gp, new(big.Int).SetUint64(gas))
	if value != nil {
		limit.Add(limit, value)
	}
	if err := g.coverCost(ctx, w, to, data, gp, limit); err != nil {
		return false, 0, err.Error()
	}
	if ctx.Err() != nil {
		return false, 0, ctx.Err().Error()
	}
	tx := types.NewTx(&types.LegacyTx{
		Nonce:    nonce,
		To:       &to,
		Value:    value,
		Gas:      gas,
		GasPrice: gp,
		Data:     data,
	})
	if err := c.beforeSign(ctx, w.Address, tx); err != nil {
		return false, 0, err.Error()
	}
	signed, err := types.SignTx(tx, types.NewEIP155Signer(big.NewInt(chainID)), w.Key)
	if err != nil {
		return false, 0, "sign: " + err.Error()
	}
	if ctx.Err() != nil {
		return false, 0, ctx.Err().Error()
	}
	if err := c.Send(ctx, signed); err != nil {
		return false, 0, "send: " + err.Error() + " tx=" + signed.Hash().Hex()
	}

	rec, err := c.WaitReceipt(ctx, signed.Hash())
	if err != nil {
		return false, 0, "receipt: " + err.Error() + " tx=" + signed.Hash().Hex()
	}
	if rec == nil || rec.TxHash != signed.Hash() {
		return false, 0, "回执不符，请核对 tx=" + signed.Hash().Hex()
	}
	cost := new(big.Int).Mul(new(big.Int).SetUint64(rec.GasUsed), gp)
	costText := new(big.Rat).SetFrac(cost, big.NewInt(1e18)).FloatString(6)
	status := "FAIL"
	if rec.Status == types.ReceiptStatusSuccessful {
		status = "ok"
	}
	return rec.Status == types.ReceiptStatusSuccessful, rec.GasUsed,
		fmt.Sprintf("%s gas=%d cost~%sDAI tx=%s", status, rec.GasUsed,
			costText, signed.Hash().Hex())
}

// approveFT 给 Arena 合约授权 FT（额度不足才发交易，仅授权本局缺口）。
func (g *Game) approveFT(ctx context.Context, w *Wallet, need *big.Int) bool {
	allow, err := g.allowanceFT(ctx, w.Address)
	if err != nil || ctx.Err() != nil {
		return false
	}
	if g.ch.managed && (allow.Cmp(entryFee) > 0 || allow.Sign() > 0 && allow.Cmp(need) < 0) {
		log.Print("已有不合适的擂台授权，先清零")
		return false
	}
	if allow.Cmp(need) >= 0 {
		return true
	}
	data := encode(selFTApprove, wordAddr(Arena), wordUint(need))
	ok, _, msg := g.sendCall(ctx, w, FT, data)
	log.Printf("%s approve FT->arena -> %v %s", short(w.Address), ok, msg)
	if !ok || ctx.Err() != nil {
		return false
	}
	now, x := g.allowanceFT(ctx, w.Address)
	return x == nil && now.Cmp(need) == 0
}

func (g *Game) allowanceFT(ctx context.Context, owner common.Address) (*big.Int, error) {
	data := encode(selFTAllowance, wordAddr(owner), wordAddr(Arena))
	r, err := g.call(ctx, FT, data)
	if err != nil {
		return nil, err
	}
	return decUint(r, 0), nil
}

func (g *Game) ftBalance(ctx context.Context, addr common.Address) *big.Int {
	r, err := g.call(ctx, FT, encode(selFTBalanceOf, wordAddr(addr)))
	if err != nil {
		return nil
	}
	return decUint(r, 0)
}

// tryEnter 尝试让钱包加入下一场。返回 true=本轮发起了进场交易。
func (g *Game) tryEnter(ctx context.Context, w *Wallet, st *PlayerState, fee *big.Int, dryRun bool) bool {
	if st.InQueue {
		return false
	}
	// hasJoined 是常驻标记（打过就一直为 1），不能当成「正在对局」；这里只看 inQueue。
	// isEligible 只是参考（含 allowance 等状态），真正的门槛用下面的 eth_call 模拟判断
	if st.Stamina == nil || st.Stamina.Sign() <= 0 {
		return false // 体力不足
	}
	if fee == nil || fee.Sign() <= 0 || fee.Cmp(entryFee) > 0 || st.FTAllowance == nil {
		return false
	}

	// 报名费拆分：arena 可抵 credit=min(arenaCredit,fee)，现金补 cash=fee-credit
	credit := big.NewInt(0)
	if st.ArenaCredit != nil && st.ArenaCredit.Sign() > 0 {
		credit = new(big.Int).Set(st.ArenaCredit)
		if credit.Cmp(fee) > 0 {
			credit.Set(fee)
		}
	}
	cash := new(big.Int).Sub(fee, credit)
	minBalance := cash
	if g.funding != nil && g.funding.requireFull {
		minBalance = entryFee
	}
	ftBal := g.ftBalance(ctx, w.Address)
	if ftBal == nil || st.ArenaCredit == nil || ftBal.Cmp(minBalance) < 0 {
		log.Printf("%s 跳过进场: FT不足 (需 %.2f, 有 %.2f, 可抵 %.2f)",
			short(w.Address), fdiv(minBalance, 1e18), fdiv(ftBal, 1e18), fdiv(credit, 1e18))
		return false
	}
	if g.ch.managed && !entryGrantOK(st.FTAllowance, fee, st.ArenaCredit) {
		return false
	}
	need := cash
	if st.FTAllowance == nil || st.FTAllowance.Cmp(need) < 0 {
		if dryRun {
			log.Printf("%s [dry-run] 将 approve+join credit=%.2f", short(w.Address), fdiv(credit, 1e18))
			return false
		}
		if !g.approveFT(ctx, w, need) {
			return false
		}
	} else if dryRun {
		log.Printf("%s [dry-run] 将 join credit=%.2f", short(w.Address), fdiv(credit, 1e18))
		return false
	}

	var data []byte
	if credit.Sign() > 0 {
		data = encode(selJoinWithRew, wordUint(credit))
	} else {
		data = selJoinGame
	}
	// 交易前模拟：allowance 已处理过，剩下的 revert（体力/资格/额度）就跳过，不浪费 gas
	if _, err := g.ch.CallFrom(ctx, w.Address, Arena, data); err != nil {
		// A failed rewards simulation must not be silently replaced with a full cash spend.
		log.Printf("%s join 模拟失败: %v", short(w.Address), err)
		return false
	}
	ok, _, msg := g.sendCall(ctx, w, Arena, data)
	verb := "joinGame"
	if credit.Sign() > 0 {
		verb = "joinGameWithRewards"
	}
	log.Printf("%s %s credit=%.2f -> %v %s", short(w.Address), verb, fdiv(credit, 1e18), ok, msg)
	return ok
}

// previewMining 调 views.previewMiningRights(player)，返回可领挖矿权数量。
func (g *Game) previewMining(ctx context.Context, addr common.Address) *big.Int {
	r, err := g.call(ctx, Views, encode(selPreviewMining, wordAddr(addr)))
	if err != nil || len(r) < 32 {
		return nil
	}
	return decUint(r, 0)
}

// simClaimStipend 用 eth_call 模拟 claimStipend，返回将到账数量（0=没有）。
func (g *Game) simClaimStipend(ctx context.Context, addr common.Address) *big.Int {
	r, err := g.ch.CallFrom(ctx, addr, g.ledger.Stipend, selClaimStipend)
	if err != nil || len(r) < 32 {
		return nil
	}
	return decUint(r, 0)
}

// tryClaims 依次检查六个领奖口：arena/mine/sect/master/stipend/vest。
func (g *Game) tryClaims(ctx context.Context, w *Wallet, dryRun bool) bool {
	addr := w.Address
	type claimJob struct {
		name  string
		to    common.Address
		sel   []byte
		probe func() *big.Int // 返回预计到账数量；nil 或 <=0 跳过
	}
	uintView := func(to common.Address, sel []byte) func() *big.Int {
		return func() *big.Int {
			v, err := g.callUint(ctx, to, encode(sel, wordAddr(addr)))
			if err != nil {
				return nil
			}
			return v
		}
	}
	jobs := []claimJob{
		{"arena", g.ledger.Reward, selClaimArenaRew, uintView(g.ledger.Reward, selArenaClaimable)},
		{"mine", g.ledger.Banner, selClaimMining, func() *big.Int { return g.previewMining(ctx, addr) }},
		{"sect", g.ledger.Sect, selClaimSect, uintView(g.ledger.Sect, selSectClaimOf)},
		{"master", g.ledger.Lineage, selLineageClaim, uintView(g.ledger.Lineage, selLineageClaimOf)},
		{"stipend", g.ledger.Stipend, selClaimStipend, func() *big.Int { return g.simClaimStipend(ctx, addr) }},
		{"vest", Vesting, selVestingClaim, uintView(Vesting, selVestingClaimable)},
	}
	for _, j := range jobs {
		if ctx.Err() != nil {
			return false
		}
		amt := j.probe()
		if amt == nil {
			if j.name == "stipend" {
				log.Printf("%s · 俸禄模拟不可用，未发起该项领取", short(addr))
				continue
			}
			log.Printf("%s · %s 读取失败，暂停后续领取和归集", short(addr), j.name)
			return false
		}
		if amt.Sign() <= 0 {
			continue
		}
		if dryRun {
			log.Printf("%s [dry-run] 将 claim %s %.4f FT", short(addr), j.name, fdiv(amt, 1e18))
			continue
		}
		ok, _, msg := g.sendCall(ctx, w, j.to, j.sel)
		log.Printf("%s claim %s %.4f -> %v %s", short(addr), j.name, fdiv(amt, 1e18), ok, msg)
		if !ok {
			return false
		}
		time.Sleep(txDelay)
	}
	return ctx.Err() == nil
}

func short(a common.Address) string {
	return a.Hex()[:8] + "…" + a.Hex()[len(a.Hex())-4:]
}

func fdiv(v *big.Int, scale float64) float64 {
	if v == nil {
		return 0
	}
	f := new(big.Float).SetInt(v)
	d := new(big.Float).SetFloat64(scale)
	q, _ := f.Quo(f, d).Float64()
	return q
}
