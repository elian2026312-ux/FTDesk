package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"math/big"
	"sync"
	"time"
)

// Gross signing exposure, not net spend: count internal transfers, grants,
// maximum entry fees and the whole gas ceiling. Failed/unknown sends stay charged.
const taskFT = 6480
const dailyFT = 12960
const taskDAI = 5
const dailyDAI = 10

var errScope = errors.New("操作不在本次确认范围，已拒绝签名")
var errBudget = errors.New("超过单任务或本库 UTC 当日安全上限，停止。已预留的额度不自动退回")

type reserved struct {
	Day     int64
	FT, DAI string
}

func (r reserved) add(day int64, ft, dai *big.Int, maxFT, maxDAI int64) (reserved, error) {
	if day <= 0 || r.Day > day || ft == nil || dai == nil || ft.Sign() < 0 || dai.Sign() < 0 {
		return r, errBudget
	}
	if r.Day < day {
		r = reserved{day, "0", "0"}
	}
	inc := func(v string, d *big.Int, n int64) string {
		b, ok := new(big.Int).SetString(v, 10)
		if !ok || b.Sign() < 0 || b.Add(b, d).Cmp(whole(n)) > 0 {
			return ""
		}
		return b.String()
	}
	a, b := inc(r.FT, ft, maxFT), inc(r.DAI, dai, maxDAI)
	if a == "" || b == "" {
		return r, errBudget
	}
	return reserved{day, a, b}, nil
}
func whole(n int64) *big.Int { return new(big.Int).Mul(big.NewInt(n), big.NewInt(1e18)) }
func (v *Vault) exposure() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.secrets == nil {
		return "解锁后可查看当日已预留额度"
	}
	x := v.secrets.Used
	if x.Day != time.Now().Unix()/86400 {
		return "今日尚无预留"
	}
	dec := func(n string) string {
		a, ok := new(big.Int).SetString(n, 10)
		if !ok {
			return "未知"
		}
		return new(big.Rat).SetFrac(a, whole(1)).FloatString(6)
	}
	return fmt.Sprintf("本库今日已预留 %s FT · %s DAI（UTC）", dec(x.FT), dec(x.DAI))
}
func (e *Engine) checkLimit(p *deskPlan) error {
	ft := whole(int64(p.Fee))
	dai := new(big.Int)
	q := p.query
	count := big.NewInt(int64(p.Total))
	if q.Action == "transfer" {
		v, err := toWei(q.Amount)
		if err != nil {
			return err
		}
		ft.Mul(v, count)
	}
	if q.Action == "fund" {
		ft.Mul(big18(q.FT), count)
		dai.Mul(big18(q.Gas), count)
	}
	if q.Action == "approve" || q.Action == "prepare" {
		ft.Mul(entryFee, count)
	}
	if _, err := (reserved{}).add(p.day, ft, dai, taskFT, taskDAI); err != nil {
		return err
	}
	e.v.mu.Lock()
	defer e.v.mu.Unlock()
	if e.v.secrets != nil {
		if _, err := e.v.secrets.Used.add(p.day, ft, dai, dailyFT, dailyDAI); err != nil {
			return err
		}
	}
	p.Notes = append(p.Notes, fmt.Sprintf("本任务限 %d FT / %d DAI；本库 UTC 每日限 %d FT / %d DAI。转账、授权、报名及最高 Gas 分别预留，非净消耗。超限即停，已签部分不回退。", taskFT, taskDAI, dailyFT, dailyDAI))
	return nil
}

type scopeKey struct{}
type gasRoundKey struct{}
type gasRound struct {
	who  common.Address
	pass int
}

const maxGasTopUpWei = 50_000_000_000_000_000

type signingScope struct {
	mu           sync.Mutex
	e            *Engine
	p            deskPlan
	master, team common.Address
	selected     map[common.Address]bool
	counts       map[string]int
	gasPaid      map[gasRound]int64
	permits      map[common.Hash]common.Address
	task         reserved
	stopped      bool
}

func scopeFor(e *Engine, p deskPlan) *signingScope {
	s := &signingScope{e: e, p: p, master: common.HexToAddress(p.Master), team: common.HexToAddress(p.Team), selected: map[common.Address]bool{}, counts: map[string]int{}, permits: map[common.Hash]common.Address{}}
	s.gasPaid = make(map[gasRound]int64)
	for _, id := range p.Addrs {
		s.selected[common.HexToAddress(id)] = true
	}
	return s
}
func (s *signingScope) canUse(a common.Address) bool {
	return a != (common.Address{}) && (a == s.master || s.selected[a])
}
func (c *Chain) scope(ctx context.Context) (*signingScope, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.readOnly {
		return nil, errors.New("只读模式禁止签名")
	}
	s, _ := ctx.Value(scopeKey{}).(*signingScope)
	if s == nil {
		if c.managed {
			return nil, errScope
		}
		return nil, nil
	}
	if s.e.ch != c || s.p.paused() || !s.p.confirmed || s.p.day != time.Now().Unix()/86400 || s.e.v.Locked() {
		return nil, errScope
	}
	return s, nil
}
func (s *signingScope) reserve(ctx context.Context, ft, dai *big.Int, from common.Address, tx *types.Transaction, authorities ...common.Address) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return errBudget
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	day := time.Now().Unix() / 86400
	if s.p.day != day {
		return errScope
	}
	// Limit retries by beneficiary, not just by the global daily ceiling.
	data := tx.Data()
	to := tx.To()
	id := from
	limit := 1
	key := "creation"
	var round gasRound
	var gasNext int64
	// A revocation is identified by its authorities, not the sponsor's empty calldata.
	// Check the whole batch atomically, including the outer transaction nonce below.
	if tx.Type() == types.SetCodeTxType {
		if len(authorities) == 0 || len(authorities) > 24 || len(authorities) != len(tx.SetCodeAuthorizations()) {
			return errScope
		}
		key = "revoke:"
		limit = (len(s.selected) + 23) / 24
		for _, signer := range authorities {
			if s.counts["authority:"+signer.Hex()] != 0 {
				return errScope
			}
		}
	}
	if to != nil && len(data) >= 4 {
		key = to.Hex() + string(data[:4])
		if *to == Arena {
			key = "entry"
		}
		if (*to == FT || *to == DAI) && bytes.Equal(data[:4], selFTTransfer) && from == s.master {
			id = decAddr(data[4:], 0)
		}
		if s.p.query.Action == "rotate" || s.p.query.Action == "play" || s.p.query.Action == "teamPlay" {
			for i, a := range s.p.Addrs {
				if (id == common.HexToAddress(a) || id == s.master && s.p.strict24()) && i < len(s.p.Counts) {
					limit = s.p.Counts[i]
					break
				}
			}
			if from == s.master && *to == DAI && id != from {
				// A count ceiling alone would let several payments consume later rounds.
				round, _ = ctx.Value(gasRoundKey{}).(gasRound)
				amount := decUint(data[4:], 1)
				if round.who != id || round.pass < 1 || round.pass > limit || !amount.IsInt64() || amount.Sign() <= 0 || amount.Int64() > maxGasTopUpWei-s.gasPaid[round] {
					return errScope
				}
				gasNext = s.gasPaid[round] + amount.Int64()
				key += fmt.Sprintf(":round:%d:", round.pass)
				limit = 10
			}
		}
		if *to == s.team && s.p.query.Action == "drop" {
			key += string(data[4:])
		}
	}
	key += id.Hex()
	nonceKey := fmt.Sprintf("%s:%d", from, tx.Nonce())
	if s.counts[key] >= limit || s.counts[nonceKey] > 0 {
		return errScope
	}
	next, err := s.task.add(day, ft, dai, taskFT, taskDAI)
	if err == nil {
		v := s.e.v
		err = v.mutate(func() error {
			r, x := v.secrets.Used.add(day, ft, dai, dailyFT, dailyDAI)
			if x != nil {
				return x
			}
			v.secrets.Used = r
			return ctx.Err()
		})
	}
	if err != nil {
		s.stopped = true
		return err
	}
	if gasNext > 0 {
		s.gasPaid[round] = gasNext
	}
	s.counts[key]++
	s.counts[nonceKey]++
	for _, signer := range authorities {
		s.counts["authority:"+signer.Hex()]++
	}
	s.permits[types.NewPragueSigner(big.NewInt(chainID)).Hash(tx)] = from
	s.task = next
	return ctx.Err()
}
func (s *signingScope) charge(ctx context.Context, from common.Address, tx *types.Transaction) error {
	if !s.canUse(from) || tx == nil || tx.Value().Sign() != 0 {
		return errScope
	}
	if _, ok := s.e.v.Wallet(from); !ok {
		return errScope
	}
	q := s.p.query
	act := q.Action
	play := act == "play" || act == "rotate" || act == "teamPlay"
	ft := new(big.Int)
	dai := tx.Cost()
	d := tx.Data()
	to := tx.To()
	master := from == s.master
	selected := s.selected[from]
	zero := common.Address{}
	if to == nil {
		if !master || act != "deploy" || !bytes.Equal(d, teamCreation()) {
			return errScope
		}
		return s.reserve(ctx, ft, dai, from, tx)
	}
	a := *to
	if tx.Type() == types.SetCodeTxType {
		if !master || a != zero || len(d) != 0 || act != "revoke" || s.team == zero || len(tx.SetCodeAuthorizations()) == 0 || len(tx.SetCodeAuthorizations()) > 24 {
			return errScope
		}
		var authorities []common.Address
		seen := map[common.Address]bool{}
		for _, v := range tx.SetCodeAuthorizations() {
			id, err := v.Authority()
			if err != nil || id == s.master || !s.selected[id] || seen[id] || v.Address != zero || v.ChainID.ToBig().Cmp(big.NewInt(chainID)) != 0 {
				return errScope
			}
			seen[id] = true
			authorities = append(authorities, id)
		}
		return s.reserve(ctx, ft, dai, from, tx, authorities...)
	}
	if len(d) < 4 || a == zero {
		return errScope
	}
	op := d[:4]
	args := d[4:]
	is := func(sel []byte) bool { return bytes.Equal(op, sel) }
	switch {
	case (a == FT || a == DAI) && is(selFTTransfer) && len(args) == 64:
		recipient := decAddr(args, 0)
		n := decUint(args, 1)
		if recipient == from || !s.canUse(recipient) || !bytes.Equal(args[:32], wordAddr(recipient)) || n.Sign() <= 0 {
			return errScope
		}
		if _, ok := s.e.v.Wallet(recipient); !ok {
			return errScope
		}
		if master {
			if !s.selected[recipient] {
				return errScope
			}
			switch act {
			case "transfer":
				v, err := toWei(q.Amount)
				if err != nil || a != FT || n.Cmp(v) != 0 {
					return errScope
				}
			case "fund":
				if a == FT && n.Cmp(big18(q.FT)) > 0 || a == DAI && n.Cmp(big18(q.Gas)) > 0 {
					return errScope
				}
			default:
				if !play || s.p.strict24() || a == FT && (!q.TopUp || n.Cmp(entryFee) > 0) || a == DAI && (!q.AutoGas || n.Cmp(big.NewInt(maxGasTopUpWei)) > 0) {
					return errScope
				}
			}
		} else if recipient != s.master || !selected || !(a == FT && (act == "sweep" && q.SweepFT || act == "harvest" || play && q.AutoSweep) || a == DAI && act == "sweep" && q.SweepGas) {
			return errScope
		}
		if a == FT {
			ft.Set(n)
		} else {
			dai.Add(dai, n)
		}
	case a == FT && is(selFTApprove) && len(args) == 64:
		dst := decAddr(args, 0)
		ft.Set(decUint(args, 1))
		if dst == zero || !bytes.Equal(args[:32], wordAddr(dst)) {
			return errScope
		}
		if dst == Arena {
			if !selected || ft.Cmp(entryFee) > 0 || !(act == "clearArena" && ft.Sign() == 0 || act == "prepare" || act == "approve" || play && !s.p.strict24()) {
				return errScope
			}
		} else if !master || dst != s.team || ft.Cmp(whole(2160)) > 0 || !(act == "clearTeam" && ft.Sign() == 0 || s.p.strict24() && q.TopUp) {
			return errScope
		}
	case a == Arena && selected && play && !s.p.strict24() && (is(selJoinGame) && len(args) == 0 || is(selJoinWithRew) && len(args) == 32):
		ft.Set(entryFee)
	case a == Registry && selected && !master && (act == "prepare" || act == "bind") && is(selBind) && len(args) == 64 && decAddr(args, 1) == s.master:
	case master && a == s.team && s.p.strict24() && is(selector("join24(address[],uint256,uint256,uint256)")):
		if len(args) != 29*32 || decUint(args, 0).Cmp(big.NewInt(128)) != 0 || decUint(args, 2).Cmp(whole(2160)) > 0 || (!q.TopUp && decUint(args, 2).Sign() != 0) || decUint(args, 4).Cmp(big.NewInt(24)) != 0 || len(s.p.Addrs) != 24 {
			return errScope
		}
		for i, id := range s.p.Addrs {
			if decAddr(args, i+5) != common.HexToAddress(id) {
				return errScope
			}
		}
		ft.Set(whole(2160))
	case master && a == s.team && (act == "enroll" || act == "drop") && is(selector("setMembers(address[],bool)")):
		if len(args) < 128 || len(args)%32 != 0 {
			return errScope
		}
		n := len(args)/32 - 3
		if n > 24 || decUint(args, 2).Cmp(big.NewInt(int64(n))) != 0 {
			return errScope
		}
		var seats []common.Address
		for i := 0; i < n; i++ {
			id := decAddr(args, i+3)
			if !s.selected[id] || id == s.master {
				return errScope
			}
			seats = append(seats, id)
		}
		if !bytes.Equal(d, teamMembers(seats, act == "enroll")) {
			return errScope
		}
	case selected && (act == "claim" || act == "harvest" || play && q.AutoClaim) && len(args) == 0:
		l := s.e.g.ledger
		if !(a == l.Reward && is(selClaimArenaRew) || a == l.Banner && is(selClaimMining) || a == l.Sect && is(selClaimSect) || a == l.Lineage && is(selLineageClaim) || a == l.Stipend && is(selClaimStipend) || a == Vesting && is(selVestingClaim)) {
			return errScope
		}
	default:
		return errScope
	}
	return s.reserve(ctx, ft, dai, from, tx)
}
func (c *Chain) beforeSign(ctx context.Context, from common.Address, tx *types.Transaction) error {
	sc, err := c.scope(ctx)
	if err != nil || sc == nil {
		return err
	}
	if c.managed {
		if err := sc.checkPeers(ctx, from, tx); err != nil {
			return err
		}
	}
	return sc.charge(ctx, from, tx)
}

// The final network boundary consumes the permission for this exact unsigned payload once.
func (s *signingScope) consume(tx *types.Transaction) error {
	if tx == nil || tx.ChainId().Cmp(big.NewInt(chainID)) != 0 {
		return errScope
	}
	signer := types.NewPragueSigner(big.NewInt(chainID))
	id, err := types.Sender(signer, tx)
	if err != nil {
		return errScope
	}
	h := signer.Hash(tx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || id == (common.Address{}) || s.permits[h] != id {
		return errScope
	}
	delete(s.permits, h)
	return nil
}
