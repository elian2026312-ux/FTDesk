package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	"math/big"
	"time"
)

// Only a zero allowance can be replaced; a nonzero grant must cover the cash leg.
func entryGrantOK(allow, fee, credit *big.Int) bool {
	if allow == nil || fee == nil || credit == nil || credit.Sign() < 0 || fee.Sign() <= 0 || fee.Cmp(entryFee) > 0 || allow.Sign() < 0 || allow.Cmp(entryFee) > 0 {
		return false
	}
	return allow.Sign() == 0 || allow.Cmp(gap(fee, credit)) >= 0
}

// Each instance belongs to one account, one round. Never reuse a balance from preview.
type roundAccount struct {
	day         int64
	who         common.Address
	requireFull bool
	gasUsed     big.Int // amount funded, not the fee charged
	pay         func(func() error) error
	master      *Wallet
	source      *Game
}

func (r *roundAccount) active(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r != nil && r.day != time.Now().Unix()/86400 {
		return errors.New("已跨日，停止新签名")
	}
	return nil
}
func gap(target, b *big.Int) *big.Int {
	n := new(big.Int).Sub(target, b)
	if n.Sign() < 0 {
		n.SetUint64(0)
	}
	return n
}
func (r *roundAccount) fillFT(ctx context.Context, fee *big.Int, before *PlayerState, serialize func(func() error) error) error {
	if !r.requireFull || r.master.Address == r.who {
		return nil
	}
	if fee == nil || fee.Sign() <= 0 || fee.Cmp(entryFee) > 0 {
		return errors.New("单场报名费异常")
	}
	return serialize(func() error {
		if err := r.active(ctx); err != nil {
			return err
		}
		g := r.source
		in, n, err := g.fastStatus(ctx, r.who, g.GameDay())
		if err != nil || in || n != before.GamesToday.Uint64() {
			return errors.New("补款前战绩或队列已变化")
		}
		b := g.ftBalance(ctx, r.who)
		if b == nil {
			return errors.New("FT 余额未知，未补款")
		}
		delta := gap(entryFee, b)
		if delta.Sign() == 0 {
			return nil
		}
		if err := g.move(ctx, r.master, r.who, FT, delta); err != nil {
			return err
		}
		now := g.ftBalance(ctx, r.who)
		if now == nil || now.Cmp(entryFee) < 0 {
			return errors.New("补款到账未确认，停止不重转")
		}
		return nil
	})
}
func (g *Game) coverCost(ctx context.Context, w *Wallet, to common.Address, data []byte, price, limit *big.Int) error {
	r := g.funding
	if err := r.active(ctx); err != nil {
		return err
	}
	b, err := g.ch.BalanceAt(ctx, w.Address)
	if err != nil || b == nil {
		return errors.New("Gas 余额未知")
	}
	canPay := r != nil && r.who == w.Address && r.pay != nil && r.master.Address != w.Address
	if !canPay {
		if b.Cmp(limit) < 0 {
			return errors.New("Gas 余额低于本笔模拟上限，未签名")
		}
		return r.active(ctx)
	}
	target := new(big.Int).Set(limit)
	// An allowance that is actually being set is immediately followed by a join. Group the two reserves in one transfer.
	if to == FT && len(data) == 68 && string(data[:4]) == string(selFTApprove) && decAddr(data[4:], 0) == Arena {
		target.Add(target, new(big.Int).Mul(price, new(big.Int).SetUint64(gasFloorJoin)))
	}
	if b.Cmp(target) >= 0 {
		return r.active(ctx)
	}
	return r.pay(func() error {
		if err := r.active(ctx); err != nil {
			return err
		}
		actual, x := g.ch.BalanceAt(ctx, w.Address)
		if x != nil || actual == nil {
			return errors.New("Gas 余额读取失败")
		}
		need := gap(target, actual)
		if need.Sign() == 0 {
			return nil
		}
		sum := new(big.Int).Add(&r.gasUsed, need)
		if sum.Cmp(big.NewInt(maxGasTopUpWei)) > 0 {
			return fmt.Errorf("本场 Gas 补差超过 0.05 DAI，停止")
		}
		erc, x := g.callUint(ctx, DAI, encode(selDAIBalanceOf, wordAddr(w.Address)))
		if x != nil || erc == nil || erc.Cmp(actual) != 0 {
			return errors.New("DAI 与原生余额不符，拒绝转账")
		}
		r.gasUsed.Set(sum)
		if err := r.source.move(ctx, r.master, w.Address, DAI, need); err != nil {
			return err
		}
		paid, x := g.ch.BalanceAt(ctx, w.Address)
		if x != nil || paid == nil || paid.Cmp(target) < 0 {
			return errors.New("Gas 到账未确认，停止不重转")
		}
		return r.active(ctx)
	})
}
