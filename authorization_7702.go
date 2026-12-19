package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/holiman/uint256"
)

// The first account is the sponsor. Only the other accounts can sign tuples.
type state7702 struct {
	unknown  bool
	nonce    uint64
	delegate common.Address
}

type prepared7702 struct {
	plan          deskPlan
	accounts      []common.Address
	before, after []state7702
	entries       []types.SetCodeAuthorization
}

// Use one node; never retry conflicting or missing answers as transport failures.
// At confirmation we verify both the receipt block and the current account state.
func (b *prepared7702) read(ctx context.Context, e *Engine, receipt *types.Receipt) ([]state7702, error) {
	return b.readSnapshot(ctx, e, receipt, nil)
}

// For a post-transaction head read, keep the previously verified receipt on
// the same canonical chain through the last pending response.
func (b *prepared7702) readSnapshot(ctx context.Context, e *Engine, receipt *types.Receipt, anchor *snapshotBlock) ([]state7702, error) {
	cc, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cl := e.ch.client()
	if cl == nil || len(b.accounts) == 0 || (!b.plan.detached() && e.teamID() != b.plan.Team) {
		return nil, errors.New("7702 节点或队伍已变，请重新核对")
	}
	team := common.HexToAddress(b.plan.Team)
	var head, header snapshotBlock
	var again *types.Receipt
	var requests, pending []rpc.BatchElem
	add := func(method string, out any, params ...any) {
		requests = append(requests, rpc.BatchElem{Method: method, Args: params, Result: out})
	}
	if receipt != nil {
		if receipt.Type != types.SetCodeTxType || receipt.Status > 1 || receipt.BlockHash == (common.Hash{}) || receipt.BlockNumber == nil || !receipt.BlockNumber.IsUint64() || receipt.BlockNumber.Sign() == 0 {
			return nil, errors.New("7702 回执缺失或异常")
		}
		head = snapshotBlock{Number: hexutil.Uint64(receipt.BlockNumber.Uint64()), Hash: receipt.BlockHash}
		add("eth_getBlockByNumber", &header, hexutil.EncodeBig(receipt.BlockNumber), false)
		add("eth_getTransactionReceipt", &again, receipt.TxHash)
	} else {
		var err error
		head, err = snapshotAt(cc, cl, "latest")
		if err != nil {
			return nil, fmt.Errorf("7702 链头未知：%w", err)
		}
	}
	tag := rpc.BlockNumberOrHashWithHash(head.Hash, true)
	var code string
	add("eth_getCode", &code, team, tag)
	shared := len(requests)
	type row struct{ code, confirmed, pending string }
	rows := make([]row, len(b.accounts))
	for i, a := range b.accounts {
		add("eth_getCode", &rows[i].code, a, tag)
		add("eth_getTransactionCount", &rows[i].confirmed, a, tag)
		if receipt == nil {
			pending = append(pending, rpc.BatchElem{Method: "eth_getTransactionCount", Args: []any{a, "pending"}, Result: &rows[i].pending})
		}
	}
	if err := cl.Client().BatchCallContext(cc, requests); err != nil {
		return nil, fmt.Errorf("7702 查询失败：%w", err)
	}
	// Fail shared proofs as a unit; preserve unaffected accounts for diagnostics.
	for _, op := range requests[:shared] {
		if op.Error != nil {
			return nil, fmt.Errorf("7702 %s：%w", op.Method, op.Error)
		}
	}
	if receipt != nil && (header != head || again == nil || again.BlockNumber == nil || again.BlockNumber.Cmp(receipt.BlockNumber) != 0 || again.BlockHash != header.Hash || again.TxHash != receipt.TxHash || again.Type != receipt.Type || again.Status != receipt.Status) {
		return nil, errors.New("7702 回执或对应区块已变化")
	}
	raw, err := hexutil.Decode(code)
	sponsor := b.accounts[0]
	if err != nil || (!b.plan.detached() && !matchesTeam(raw, team, sponsor) && !(b.plan.query.Action == "revoke" && codePinned(parseArtifact(legacyArtifact), raw, team, sponsor))) {
		return nil, errors.New("7702 队伍合约或绑定主号不匹配")
	}
	if receipt == nil {
		if err := cl.Client().BatchCallContext(cc, pending); err != nil {
			return nil, fmt.Errorf("7702 待确认序号查询失败：%w", err)
		}
	}
	out := make([]state7702, len(rows))
	var issues []error
	for i, r := range rows {
		index := shared + i*2
		failed := requests[index].Error != nil || requests[index+1].Error != nil
		n, x := hexutil.DecodeUint64(r.confirmed)
		data, y := hexutil.Decode(r.code)
		if receipt == nil {
			p, z := hexutil.DecodeUint64(r.pending)
			failed = failed || pending[i].Error != nil || z != nil || p != n || n == math.MaxUint64
		}
		if failed || x != nil || y != nil {
			out[i].unknown = true
			issues = append(issues, fmt.Errorf("%s 代码或序号缺失、异常或有待确认交易", short(b.accounts[i])))
			continue
		}
		out[i].nonce = n
		if len(data) > 0 {
			target, ok := types.ParseDelegation(data)
			if i == 0 || !ok || target != team {
				out[i].unknown = true
				issues = append(issues, fmt.Errorf("%s 非普通主号或外部委托，拒绝覆盖或清除", short(b.accounts[i])))
				continue
			}
			out[i].delegate = target
		}
	}
	if receipt == nil {
		if anchor != nil {
			if head.Number < anchor.Number || head.Number == anchor.Number && head.Hash != anchor.Hash {
				return nil, errors.New("7702 当前快照落后或与回执冲突")
			}
			if err := anchor.checkCanonical(cc, cl); err != nil {
				return nil, fmt.Errorf("7702 回执区块复查失败：%w", err)
			}
		}
		after, err := snapshotAt(cc, cl, "latest")
		if err != nil || after != head {
			return nil, errors.New("7702 链头变化或未知，停止")
		}
	}
	if cl != e.ch.client() || (!b.plan.detached() && e.teamID() != b.plan.Team) {
		return nil, errors.New("7702 节点或队伍已切换")
	}
	if cc.Err() != nil {
		return nil, cc.Err()
	}
	return out, errors.Join(issues...)
}

func (b *prepared7702) deadline() time.Time {
	cut := time.Unix((b.plan.day+1)*86400, 0)
	if !b.plan.expires.IsZero() {
		cut = minTime(cut, b.plan.expires)
	}
	return cut
}
func (b *prepared7702) validAt(ctx context.Context, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if now.Unix()/86400 != b.plan.day || !now.Before(b.deadline()) {
		return errors.New("7702 已跨日或确认单过期，停止签名和广播")
	}
	if d, ok := ctx.Deadline(); ok && !now.Before(d) {
		return context.DeadlineExceeded
	}
	return nil
}

// Return separate sponsor and seat diagnostics. Never treat missing data as zero.
func (b *prepared7702) report(label string, got []state7702, err error) (string, bool) {
	var ok, failed, unknown int
	var details []string
	master := "未知"
	for i, want := range b.after {
		status := "未知"
		if i < len(got) && !got[i].unknown {
			status = "不符"
			if got[i] == want {
				status = "匹配"
			}
		}
		if i == 0 {
			master = status
			continue
		}
		switch status {
		case "匹配":
			ok++
			continue
		case "不符":
			failed++
		default:
			unknown++
		}
		details = append(details, fmt.Sprintf("%s%s", short(b.accounts[i]), status))
	}
	msg := fmt.Sprintf("%s 主号%s，匹配%d、不符%d、未知%d", label, master, ok, failed, unknown)
	if len(details) > 0 {
		msg += "（" + strings.Join(details, "、") + "）"
	}
	if err != nil && len(got) == 0 {
		msg += "：" + err.Error()
	}
	return msg, err == nil && master == "匹配" && failed+unknown == 0
}

func (b *prepared7702) recheck(ctx context.Context, e *Engine) error {
	now, err := b.read(ctx, e, nil)
	if err != nil {
		return err
	}
	if !slices.Equal(now, b.before) || b.plan.day != time.Now().Unix()/86400 {
		return errors.New("7702 交易序号、委托或日期变化，未广播")
	}
	return ctx.Err()
}

func (e *Engine) change7702(ctx context.Context, p deskPlan, m *Wallet, ws []*Wallet) error {
	if e.ch.readOnly {
		return errors.New("只读模式禁止委托签名")
	}
	if len(ws) == 0 || len(ws) > 24 || !common.IsHexAddress(p.Master) || common.HexToAddress(p.Master) != m.Address || p.day != time.Now().Unix()/86400 {
		return errors.New("7702 计划失效")
	}
	dst := common.HexToAddress(p.Team)
	if dst == (common.Address{}) || dst == m.Address {
		return errors.New("7702 队伍目标异常")
	}
	b := &prepared7702{plan: p, accounts: []common.Address{m.Address}}
	for _, w := range ws {
		if w == nil || w.Address == (common.Address{}) || w.Address == dst || slices.Contains(b.accounts, w.Address) {
			return errors.New("7702 账号重复或无效")
		}
		b.accounts = append(b.accounts, w.Address)
	}
	if p.query.Action == "revoke" {
		dst = common.Address{}
	} else if p.query.Action != "delegate" {
		return errors.New("不支持的 7702 操作")
	}
	if err := b.validAt(ctx, time.Now()); err != nil {
		return err
	}
	before, err := b.read(ctx, e, nil)
	if err != nil {
		return err
	}
	if err = b.validAt(ctx, time.Now()); err != nil {
		return err
	}
	if e.ch.managed {
		if p.query.Action != "revoke" {
			return errScope
		}
		var proof readSet
		ns := map[common.Address]uint64{}
		for i, a := range b.accounts {
			proof.add("eth_getCode", a)
			ns[a] = before[i].nonce
		}
		if proof.strictRead(ctx, e.ch, nil) != nil || e.ch.corroborate(ctx, &proof, ns) != nil {
			return errPeers
		}
		for i, op := range proof.items {
			code := *op.Result.(*hexutil.Bytes)
			if i == 0 && len(code) != 0 {
				return errPeers
			}
			if i > 0 {
				target, ok := types.ParseDelegation(code)
				if !ok || target != common.HexToAddress(p.Team) {
					return errPeers
				}
			}
		}
	}
	b.before = before
	b.after = slices.Clone(before)
	for i, w := range ws {
		account := before[i+1]
		if account.delegate == dst {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if w.Key == nil {
			return errors.New("委托签名身份缺失")
		}
		if err = b.validAt(ctx, time.Now()); err != nil {
			return err
		}
		sc, err := e.ch.scope(ctx)
		if err != nil {
			return err
		}
		if sc != nil && (!sc.selected[w.Address] || sc.master != m.Address || sc.p.Team != p.Team || sc.p.query.Action != p.query.Action) {
			return errScope
		}
		entry, x := types.SignSetCode(w.Key, types.SetCodeAuthorization{ChainID: *uint256.NewInt(chainID), Address: dst, Nonce: account.nonce})
		if x != nil {
			return x
		}
		signer, x := entry.Authority()
		if x != nil || signer != w.Address {
			return errors.New("7702 签名地址不符")
		}
		b.entries = append(b.entries, entry)
		b.after[i+1] = state7702{nonce: account.nonce + 1, delegate: dst}
	}
	if err = b.validAt(ctx, time.Now()); err != nil {
		return err
	}
	if len(b.entries) == 0 {
		return nil
	}
	b.after[0].nonce++
	zero := common.Address{}
	r, err := e.teamTx(ctx, m, &zero, nil, b)
	if r == nil {
		return fmt.Errorf("7702 未确认；不要盲目重发，逐号核对委托及序号：%w", err)
	}
	// Even a failed outer execution can leave applied delegations behind.
	cl := e.ch.client()
	at, ax := b.read(ctx, e, r)
	var anchor *snapshotBlock
	if ax == nil {
		anchor = &snapshotBlock{Number: hexutil.Uint64(r.BlockNumber.Uint64()), Hash: r.BlockHash}
	}
	now, nx := b.readSnapshot(ctx, e, nil, anchor)
	if cl != e.ch.client() {
		now, nx = nil, errors.New("7702 核对期间节点切换")
	}
	a, aok := b.report("回执块", at, ax)
	n, nok := b.report("当前", now, nx)
	if err != nil || !aok || !nok {
		return fmt.Errorf("7702 可能部分生效，勿重发 · %s；%s；交易 %s 状态 %d", a, n, r.TxHash.Hex(), r.Status)
	}
	return ctx.Err()
}
