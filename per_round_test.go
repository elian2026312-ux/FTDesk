package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func roundFixture(n int) (addrReq, []SeatMeta, Snapshot) {
	q := addrReq{Action: "play", Size: 24, Rounds: 6, Mode: "flexible", TopUp: true}
	sn := Snapshot{Ready: true, Updated: time.Now().Unix(), Fee: 90, GasGwei: 12}
	ms := []SeatMeta{{Kind: "master", Address: fmt.Sprintf("0x%040x", 999)}}
	for i := 1; i <= n; i++ {
		m := SeatMeta{Kind: "member", Address: fmt.Sprintf("0x%040x", i)}
		ms = append(ms, m)
		q.Addrs = append(q.Addrs, m.Address)
		sn.Seats = append(sn.Seats, SeatView{SeatMeta: m, Stamina: 12, FT: 40, Claimable: 15, DAI: 1, Approved: 90})
	}
	return q, ms, sn
}
func TestWalletTargetNotBudget(t *testing.T) {
	q, ms, sn := roundFixture(1)
	if s := defaultSettings(); s.FTTarget != 90 || s.GasTarget != 0 {
		t.Errorf("unsafe bulk defaults %v", s)
	}
	p, err := planFor(q, ms, sn, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(p.Notes, " ")
	if p.Fee != 540 || !strings.Contains(notes, "首轮预计补 50 FT") || !strings.Contains(notes, "不是预存") {
		t.Error(notes)
	}
	sn.Fee = 80
	p, err = planFor(q, ms, sn, Settings{})
	if err != nil || !strings.Contains(strings.Join(p.Notes, " "), "首轮预计补 50 FT") {
		t.Errorf("preview reduced the 90 FT wallet target: %v, %v", p.Notes, err)
	}
	sn.Fee = 90
	sn.Seats[0].FT = 90
	p, err = planFor(q, ms, sn, Settings{})
	if err != nil || !strings.Contains(strings.Join(p.Notes, " "), "首轮预计补 0 FT") {
		t.Error("must not add to full wallet", err)
	}
}
func TestGasOptInNotFixedPointThree(t *testing.T) {
	q, ms, sn := roundFixture(1)
	sn.Seats[0].DAI = 0
	if _, err := planFor(q, ms, sn, Settings{}); err == nil {
		t.Fatal("empty without permission")
	}
	if err := json.Unmarshal([]byte(`{"autoGas":true}`), &q); err != nil {
		t.Fatal(err)
	}
	p, err := planFor(q, ms, sn, Settings{})
	if err != nil || !strings.Contains(strings.Join(p.Notes, " "), "Gas 补差") {
		t.Error("need auto gas plan", err)
	}
	sn.Seats[0].DAI = -1
	if _, err := planFor(q, ms, sn, Settings{}); err == nil {
		t.Error("unknown DAI")
	}
	sn.Seats[0].DAI = .02
	json.Unmarshal([]byte(`{"autoGas":false}`), &q)
	if _, err := planFor(q, ms, sn, Settings{}); err != nil {
		t.Error("valid small balance requires live estimate", err)
	}
}

func TestExactGroupPlan(t *testing.T) {
	q, ms, sn := roundFixture(24)
	q.Mode = "together"
	q.Rounds = 1
	if _, err := planFor(q, ms, sn, Settings{}); err == nil {
		t.Error("unverified group was treated as 24 independent signers")
	}
	for i := range sn.Seats {
		sn.Seats[i].DAI = 0
		sn.Seats[i].Delegation = fmt.Sprintf("0x%040x", 456)
		sn.Seats[i].RosterKnown = true
		sn.Seats[i].Enrolled = true
	}
	for _, action := range []string{"play", "rotate", "teamPlay"} {
		q.Action = action
		p, err := planFor(q, ms, sn, Settings{})
		if err != nil || len(p.Addrs) != 24 || p.Fee != 2160 || !strings.Contains(strings.Join(p.Notes, " "), "首轮预计补 1200 FT") || !strings.Contains(p.Title, "等齐") {
			t.Errorf("bad strict %s %s %v", action, p.Title, err)
		}
	}
	q.Action = "rotate"
	q.Rounds = 6
	p, err := planFor(q, ms, sn, Settings{})
	if err != nil || p.Total != 144 || p.Fee != 12960 {
		t.Error("repeat", err)
	}
	sn.Seats[2].Games = 1
	if _, err = planFor(q, ms, sn, Settings{}); err == nil {
		t.Error("unequal rounds must not shrink the group")
	}
	sn.Seats[2].Games = 0
	q.Action = "play"
	q.TopUp = false
	if _, err := planFor(q, ms, sn, Settings{}); err == nil {
		t.Error("underfunded")
	}
	q.TopUp = true
	for _, adjust := range []func(*addrReq){func(a *addrReq) { a.Addrs = a.Addrs[:23] }, func(a *addrReq) { a.Addrs = append(a.Addrs, ms[0].Address) }, func(a *addrReq) { a.Size = 23 }, func(a *addrReq) { a.AutoClaim = true }, func(a *addrReq) { a.AutoGas = true }} {
		q2 := q
		adjust(&q2)
		if _, err := planFor(q2, ms, sn, Settings{MasterPlay: true}); err == nil {
			t.Error("must not split, overfund, or run side jobs")
		}
	}
	q.Action = "teamPlay"
	q.Mode = "flexible"
	if _, err := planFor(q, ms, sn, Settings{}); err == nil {
		t.Error("strict bypass")
	}
}
