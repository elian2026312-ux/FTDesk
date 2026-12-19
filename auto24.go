package main

import (
	"context"
	"fmt"
	"time"
)

type auto24 struct {
	timeout, interval time.Duration
	read              func(context.Context) (*PlayerState, error)
	enter             func(*PlayerState) bool
	check             func(context.Context) (bool, uint64, error)
	progress          func(int)
	claim             func() bool
}

// 未确认的报名不重发。入场前只重试读取，报名后只轮询队列和当日战绩。
func (a auto24) wait(parent context.Context, ready func(context.Context) bool) error {
	ctx, cancel := context.WithTimeout(parent, a.timeout)
	defer cancel()
	for ctx.Err() == nil {
		if ready(ctx) {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(a.interval):
		}
	}
	return ctx.Err()
}
func (a auto24) play(ctx context.Context, rounds int) error {
	done, last := 0, 0
	var floor uint64
	for done < rounds {
		var st *PlayerState
		err := a.wait(ctx, func(c context.Context) bool {
			s, e := a.read(c)
			if e != nil || s == nil || s.InQueue || s.Stamina == nil || s.GamesToday == nil || !s.GamesToday.IsUint64() || s.GamesToday.Uint64() < floor {
				return false
			}
			st = s
			return true
		})
		if err != nil {
			return fmt.Errorf("入场前等待: %w", err)
		}
		if st.Stamina.Sign() <= 0 {
			break
		}
		before := st.GamesToday.Uint64()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !a.enter(st) {
			return fmt.Errorf("入场未确认，停止重发，请核对交易记录")
		}
		jumped := false
		err = a.wait(ctx, func(c context.Context) bool {
			queued, n, e := a.check(c)
			if e == nil && n > before && n-before != 1 {
				jumped = true
				return true
			}
			if e != nil || queued || n <= before {
				return false
			}
			floor = n
			return true
		})
		if err != nil {
			return fmt.Errorf("战绩未确认，请核对后再启动: %w", err)
		}
		if jumped {
			return fmt.Errorf("战绩跳变，停止并核对后再启动")
		}
		done++
		a.progress(done)
		if done%6 == 0 && ctx.Err() == nil {
			if !a.claim() {
				return fmt.Errorf("领奖未确认，暂停该号")
			}
			last = done
		}
	}
	if done > last && ctx.Err() == nil && !a.claim() {
		return fmt.Errorf("收尾领奖未确认")
	}
	return ctx.Err()
}
