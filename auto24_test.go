package main

import (
	"context"
	"math/big"
	"testing"
	"time"
)

func TestPlanGuard(t *testing.T) {
	for _, n := range []int{0, 13} {
		if (&Engine{}).Play(nil, n) == nil {
			t.Fatal("错误场数")
		}
	}
	if (&Engine{}).Play([]string{"0x0000000000000000000000000000000000000001", "0x0000000000000000000000000000000000000001"}, 1) == nil {
		t.Fatal("重复地址")
	}
}
func TestStopAndWait(t *testing.T) {
	for _, mode := range []string{"queued", "timeout", "uncertain", "cancel", "partial", "claimFail", "empty"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			joins, claims, done := 0, 0, 0
			a := auto24{interval: time.Millisecond, timeout: 20 * time.Millisecond, read: func(context.Context) (*PlayerState, error) {
				stam := 1
				if mode == "empty" {
					stam = 0
				}
				return &PlayerState{InQueue: mode == "queued", Stamina: big.NewInt(int64(stam)), GamesToday: big.NewInt(0)}, nil
			}, enter: func(*PlayerState) bool {
				joins++
				if mode == "cancel" {
					cancel()
				}
				return mode != "uncertain"
			}, check: func(context.Context) (bool, uint64, error) { return mode == "timeout", 1, nil }, progress: func(n int) { done = n }, claim: func() bool { claims++; return mode != "claimFail" }}
			err := a.play(ctx, 1)
			if (err == nil) != (mode == "partial" || mode == "empty") {
				t.Fatal(err)
			}
			want := 1
			if mode == "queued" || mode == "empty" {
				want = 0
			}
			if joins != want {
				t.Fatal(joins)
			}
			expect := 0
			if mode == "partial" || mode == "claimFail" {
				expect = 1
			}
			if claims != expect || done != expect {
				t.Fatal(claims, done)
			}
		})
	}
}
func TestConfirmedRounds(t *testing.T) {
	joins, claims, done, polls := 0, 0, 0, 0
	a := auto24{timeout: time.Second, interval: time.Millisecond,
		read: func(context.Context) (*PlayerState, error) {
			return &PlayerState{Stamina: big.NewInt(12), GamesToday: big.NewInt(int64(done))}, nil
		},
		enter: func(*PlayerState) bool { joins++; return true },
		check: func(context.Context) (bool, uint64, error) {
			polls++
			if polls%3 == 1 {
				return false, uint64(done), nil
			}
			return polls%3 == 2, uint64(joins), nil
		},
		progress: func(n int) {
			if polls != 3*n {
				t.Fatal("提前记场")
			}
			done = n
		}, claim: func() bool { claims++; return true }}
	if err := a.play(context.Background(), 12); err != nil || joins != 12 || claims != 2 || done != 12 {
		t.Fatal(err, joins, claims, done)
	}
}
