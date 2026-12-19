package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/holiman/uint256"
	"log"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (e *Engine) teamPath() string { return filepath.Join(e.dataDir, "ft-team.address") }
func (e *Engine) teamID() string   { e.mu.Lock(); defer e.mu.Unlock(); return e.team }
func (e *Engine) saveTeam(id string) error {
	if err := os.MkdirAll(e.dataDir, 0700); err != nil {
		return err
	}
	if err := writeLocal(e.teamPath(), []byte(id)); err != nil {
		return err
	}
	e.mu.Lock()
	e.team = id
	e.mu.Unlock()
	return nil
}
func (e *Engine) codeAt(ctx context.Context, a common.Address) ([]byte, error) {
	var out []byte
	err := e.ch.retry(ctx, func(c context.Context, cl *ethclient.Client) error {
		b, err := cl.CodeAt(c, a, nil)
		out = b
		return err
	})
	return out, err
}
func (e *Engine) verifyTeam(c context.Context, id string, m common.Address) error {
	if !common.IsHexAddress(id) || m == (common.Address{}) {
		return errors.New("请先载入本版 FT 队伍合约和主号")
	}
	if err := e.ensure(c); err != nil {
		return err
	}
	a := common.HexToAddress(id)
	code, err := e.codeAt(c, a)
	if err != nil {
		return err
	}
	if !matchesTeam(code, a, m) && !codePinned(parseArtifact(legacyArtifact), code, a, m) {
		return errors.New("合约字节码、绑定主号或实现地址不匹配，已拒绝；不要输入原擂台 Squad")
	}
	return nil
}
func (s *Server) checkTeam(w http.ResponseWriter, r *http.Request) error {
	var q struct{ Address, Password string }
	if err := body(r, &q); err != nil {
		return err
	}
	e := s.e
	id := strings.TrimSpace(q.Address)
	if id != "" {
		var master common.Address
		for _, m := range e.v.Meta() {
			if m.Kind == "master" {
				master = common.HexToAddress(m.Address)
			}
		}
		if err := e.verifyTeam(r.Context(), id, master); err != nil {
			return err
		}
		id = common.HexToAddress(id).Hex()
	}
	if e.teamID() == id {
		s.ok(w, id)
		return nil
	}
	if err := s.verify(q.Password, false); err != nil {
		return err
	}
	if e.teamID() != "" {
		if err := e.safeToChange(r.Context(), true); err != nil {
			return err
		}
	}
	if err := e.saveTeam(id); err != nil {
		return err
	}
	log.Print("FT 队伍配置已更新，未签名")
	s.ok(w, id)
	go e.Refresh(context.Background())
	return nil
}
func (p deskPlan) strict24() bool {
	q := p.query
	return q.Action == "teamPlay" || (q.Action == "play" || q.Action == "rotate") && q.Mode == "together"
}
func (e *Engine) allowVersion(ctx context.Context, p deskPlan, owner common.Address) error {
	a := common.HexToAddress(p.Team)
	code, err := e.codeAt(ctx, a)
	if err != nil {
		return err
	}
	if matchesTeam(code, a, owner) {
		return nil
	}
	if (p.query.Action == "revoke" || p.query.Action == "drop") && codePinned(parseArtifact(legacyArtifact), code, a, owner) {
		return nil
	}
	return errors.New("需要已核验的 FTTeam V2。V1 仅可撤销、移出；不能用于等齐打")
}
func (e *Engine) teamPreview(ctx context.Context, p *deskPlan) error {
	if p.cleanup() {
		return e.recoveryPreview(ctx, p)
	}
	switch p.query.Action {
	case "enroll", "drop", "delegate", "revoke", "teamPlay", "clearTeam":
	case "deploy":
		if e.teamID() != "" {
			return errors.New("请先核实旧队伍的授权并断开，不覆盖旧队伍")
		}
		return nil
	default:
		if !p.strict24() {
			return nil
		}
	}
	p.Team = e.teamID()
	master := common.HexToAddress(p.Master)
	if err := e.verifyTeam(ctx, p.Team, master); err != nil {
		return err
	}
	if err := e.allowVersion(ctx, *p, master); err != nil {
		return err
	}
	team := common.HexToAddress(p.Team)
	if p.query.Action == "clearTeam" {
		n, err := e.teamAllowance(ctx, master, team)
		if err != nil {
			return err
		}
		if n.Sign() == 0 {
			return errors.New("额度为零，无须清除")
		}
		p.Notes = append(p.Notes, fmt.Sprintf("当前额度 %.8f FT → 0，需主号支付 Gas。", ftf(n)))
	}
	if p.strict24() {
		if code, x := e.codeAt(ctx, master); x != nil || len(code) != 0 {
			return errors.New("主号不是可验证的普通账户")
		}
		var as []common.Address
		for _, id := range p.Addrs {
			as = append(as, common.HexToAddress(id))
		}
		if _, _, x := e.groupReady(ctx, *p, as, master, team, nil); x != nil {
			return x
		}
		p.Notes = append(p.Notes, "最多等空队列 3 分钟；报名整笔模拟通过才签名。24 席名单、局号、结算和战绩均须通过。未验证主网兼容性。")
	}
	return nil
}
func (e *Engine) teamTx(ctx context.Context, m *Wallet, to *common.Address, data []byte, auth *prepared7702) (*types.Receipt, error) {
	return e.checkedTeamTx(ctx, ctx, m, to, data, auth, nil)
}

// The short contract deadline bounds estimation, signing, and broadcast, not
// the read-only receipt lookup for a transaction that has already been sent.
func (e *Engine) checkedTeamTx(parent, window context.Context, m *Wallet, to *common.Address, data []byte, auth *prepared7702, check func(context.Context) error) (*types.Receipt, error) {
	if e.ch.readOnly {
		return nil, errors.New("只读模式禁止战队交易")
	}
	ctx := window
	if _, err := e.ch.scope(ctx); err != nil {
		return nil, err
	}
	var cutoff time.Time
	if auth != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(window, auth.deadline())
		defer cancel()
	}
	if to != nil && len(data) >= 4 && string(data[:4]) == string(selector("join24(address[],uint256,uint256,uint256)")) {
		until := decUint(data[4:], 3)
		if len(data) != 4+32*(4+1+24) || !until.IsInt64() || until.Int64() > time.Now().Unix()+30 || *to != common.HexToAddress(e.teamID()) {
			return nil, errors.New("整组交易参数或期限异常")
		}
		cutoff = time.Unix(until.Int64(), 0).Add(-3 * time.Second)
		if !time.Now().Before(cutoff) {
			return nil, errors.New("报名签名窗口不足，未发送")
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(window, cutoff)
		defer cancel()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	gp, err := e.ch.livePrice(ctx)
	if err != nil {
		return nil, err
	}
	nonce, err := e.ch.PendingNonce(ctx, m.Address)
	if err != nil {
		return nil, err
	}
	var raw *types.Transaction
	id := big.NewInt(chainID)
	if auth != nil {
		if len(auth.entries) < 1 || len(auth.entries) > 24 || to == nil || *to != (common.Address{}) || len(data) > 0 || len(auth.before) == 0 || len(auth.accounts) != len(auth.before) || auth.accounts[0] != m.Address || nonce != auth.before[0].nonce {
			return nil, errors.New("委托批次无效")
		}
		fee := uint256.MustFromBig(gp)
		raw = types.NewTx(&types.SetCodeTx{ChainID: uint256.NewInt(chainID), GasTipCap: fee, GasFeeCap: fee, Nonce: nonce, To: *to, Gas: 60000 + 40000*uint64(len(auth.entries)), AuthList: auth.entries})
	} else {
		var gas uint64
		err = e.ch.retry(ctx, func(c context.Context, cl *ethclient.Client) error {
			msg := ethereum.CallMsg{From: m.Address, To: to, Data: data, GasPrice: gp}
			n, x := cl.EstimateGas(c, msg)
			gas = n
			return x
		})
		if err != nil || gas == 0 || gas > 12000000 {
			return nil, fmt.Errorf("整笔模拟失败或 Gas 超限，未拆单，请检查席位与额度：%v", err)
		}
		raw = types.NewTx(&types.LegacyTx{To: to, Data: data, Nonce: nonce, GasPrice: gp, Gas: gas + gas/5 + 10000})
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if raw.Gas() > 12000000 {
		return nil, errors.New("含余量 Gas 超限，未签名")
	}
	bal, x := e.ch.BalanceAt(ctx, m.Address)
	if x != nil || bal == nil || bal.Cmp(raw.Cost()) < 0 {
		return nil, errors.New("主号 Gas 余额不足或未知")
	}
	if auth != nil {
		if err = auth.recheck(ctx, e); err != nil {
			return nil, err
		}
	}
	if check != nil {
		if err = check(ctx); err != nil {
			return nil, err
		}
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if !cutoff.IsZero() && !time.Now().Before(cutoff) {
		return nil, errors.New("报名将过期，未签名")
	}
	if auth != nil {
		if err = auth.validAt(ctx, time.Now()); err != nil {
			return nil, err
		}
	}
	if err := e.ch.beforeSign(ctx, m.Address, raw); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if auth != nil {
		if err := auth.validAt(ctx, time.Now()); err != nil {
			return nil, err
		}
	}
	signed, err := types.SignTx(raw, types.NewPragueSigner(id), m.Key)
	if err != nil {
		return nil, err
	}
	h := signed.Hash()
	if !cutoff.IsZero() && !time.Now().Before(cutoff) {
		return nil, errors.New("报名将过期，未广播")
	}
	if auth != nil {
		if err = auth.validAt(ctx, time.Now()); err != nil {
			return nil, err
		}
	}
	log.Printf("队伍操作 · tx=%s", h.Hex())
	if err = e.ch.Send(ctx, signed); err != nil {
		return nil, fmt.Errorf("广播未确认，勿自动重试：%w", err)
	}
	r, err := e.ch.WaitReceipt(parent, h)
	if err == nil && auth != nil && r != nil && r.TxHash == h && r.Status != 1 {
		return r, errors.New("7702 外层交易失败，仍须逐号核验")
	}
	if err != nil || r == nil || r.Status != 1 || r.TxHash != h {
		return nil, fmt.Errorf("状态未确认，请核查 %s，包括委托状态", h.Hex())
	}
	paid := r.EffectiveGasPrice
	if paid == nil {
		paid = gp
	}
	log.Printf("已确认 · 区块 %v · Gas %d · 费用约 %.8f DAI", r.BlockNumber, r.GasUsed, ftf(new(big.Int).Mul(paid, new(big.Int).SetUint64(r.GasUsed))))
	return r, nil
}
func (e *Engine) teamWork(ctx context.Context, j *Job, p deskPlan, ws []*Wallet, m *Wallet) error {
	masterCode, err := e.codeAt(ctx, m.Address)
	if err != nil || len(masterCode) != 0 {
		return errors.New("主号必须是无外部委托的普通账户")
	}
	kind := p.query.Action
	if kind == "deploy" {
		if e.teamID() != "" {
			return errors.New("请核实并处理旧队伍授权后断开，禁止覆盖")
		}
		r, err := e.teamTx(ctx, m, nil, teamCreation(), nil)
		if err != nil {
			return err
		}
		id := r.ContractAddress.Hex()
		log.Printf("部署地址 %s", id)
		if err = e.verifyTeam(ctx, id, m.Address); err != nil {
			return err
		}
		if err = e.saveTeam(id); err != nil {
			return err
		}
		e.progress(j, 1, "已校验并载入")
		return nil
	}
	if p.detached() && p.confirmed {
		if kind == "clearTeam" {
			return e.clearGap(ctx, j, m, common.HexToAddress(p.Team))
		}
		if err := e.change7702(ctx, p, m, ws); err != nil {
			return err
		}
		e.progress(j, len(ws), "已核实清除委托")
		return nil
	}
	if p.Team != e.teamID() {
		return errors.New("队伍变更，请重新预览")
	}
	if err = e.verifyTeam(ctx, p.Team, m.Address); err != nil {
		return err
	}
	team := common.HexToAddress(p.Team)
	if err = e.allowVersion(ctx, p, m.Address); err != nil {
		return err
	}
	if kind == "clearTeam" {
		return e.clearGap(ctx, j, m, team)
	}
	var as []common.Address
	for _, w := range ws {
		if w.Address == m.Address {
			return errors.New("请勿委托主号")
		}
		as = append(as, w.Address)
	}
	if p.strict24() {
		return e.groupRounds(ctx, j, p, as, m, team)
	}
	for start := 0; start < len(as); start += 24 {
		end := min(start+24, len(as))
		batch := as[start:end]
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch kind {
		case "enroll", "drop":
			want := kind == "enroll"
			if _, err = e.teamTx(ctx, m, &team, teamMembers(batch, want), nil); err != nil {
				return err
			}
			for _, addr := range batch {
				v, x := e.g.callUint(ctx, team, encode(selector("member(address)"), wordAddr(addr)))
				if x != nil || (v.Sign() != 0) != want {
					return fmt.Errorf("名册核验失败 %s", short(addr))
				}
			}
		case "delegate", "revoke":
			if err = e.change7702(ctx, p, m, ws[start:end]); err != nil {
				return err
			}
		default:
			return errors.New("操作不支持")
		}
		e.progress(j, end, p.Title)
		log.Printf("%s 核验 %d/%d", p.Title, end, len(as))
	}
	return ctx.Err()
}
