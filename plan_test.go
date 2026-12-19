package main

import (
	"context"
	"fmt"
	"math/big"
	"testing"
	"time"
)

func TestPlanMatrix(t *testing.T) {
	ms := []SeatMeta{}
	sn := Snapshot{Ready: true, Updated: time.Now().Unix(), Fee: 90}
	q := addrReq{Action: "rotate", Size: 2, Rounds: 12, Mode: "flexible"}
	for i, games := range []int64{0, 2, 11, 12, 8} {
		m := SeatMeta{Address: fmt.Sprintf("0x%040x", i+1), Kind: "member"}
		if i == 0 {
			m.Kind = "master"
		}
		ms = append(ms, m)
		q.Addrs = append(q.Addrs, m.Address)
		sn.Seats = append(sn.Seats, SeatView{SeatMeta: m, Stamina: 12 - games, Games: games, FT: 1000, DAI: 1})
	}
	p, err := planFor(q, ms, sn, Settings{})
	if err != nil || p.Total != 15 || len(p.Addrs) != 3 || p.Addrs[0] != q.Addrs[1] || p.Fee != 1350 || len(p.Skips) != 2 {
		t.Fatal(p, err)
	}
	q.Mode = "together"
	sn.Seats[2].InQueue = true
	if _, err = planFor(q, ms, sn, Settings{}); err == nil {
		t.Fatal("整组被占用不能通过")
	}
	q.Mode = "flexible"
	q.Action = "play"
	q.Rounds = 1
	p, err = planFor(q, ms, sn, Settings{MasterPlay: true})
	if err != nil || p.Total != 3 {
		t.Fatal(p, err)
	}
	q.Addrs = append(q.Addrs, q.Addrs[1])
	if _, err = planFor(q, ms, sn, Settings{}); err == nil {
		t.Fatal("重复账号")
	}
	q = addrReq{Action: "transfer", Amount: "0.123456789012345678", Addrs: []string{ms[0].Address, ms[1].Address}}
	p, err = planFor(q, ms, sn, Settings{})
	if err != nil || p.Total != 1 || p.Addrs[0] != ms[1].Address {
		t.Fatal(err, p)
	}
	v, err := toWei(q.Amount)
	if err != nil || v.Cmp(big.NewInt(123456789012345678)) != 0 {
		t.Fatal(v, err)
	}
	for _, n := range []string{"0.00000000000000000001", "-1", "1e10", "", "NaN", "1000001"} {
		if _, err := toWei(n); err == nil {
			t.Fatal(n)
		}
	}
}
func TestRotationOrder(t *testing.T) {
	var order string
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := deskPlan{Addrs: []string{"a", "b", "c"}, Counts: []int{2, 1, 2}}
	err := p.passes(ctx, 2, func(n int, ids []int) error { order += fmt.Sprint(ids); return nil })
	if err != nil || order != "[0 1][2][0 2]" {
		t.Fatal(err, order)
	}
	cancel()
	if p.passes(ctx, 2, func(int, []int) error { t.Fatal("cancel"); return nil }) == nil {
		t.Fatal("not stopped")
	}
}
