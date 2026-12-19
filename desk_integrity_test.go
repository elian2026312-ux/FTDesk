package main

import (
	"context"
	"github.com/ethereum/go-ethereum/common"
	"github.com/tyler-smith/go-bip39"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func freshLocal(t *testing.T) *Server {
	t.Helper()
	s := deskServer(t)
	ent, err := bip39.NewEntropy(128)
	if err != nil {
		t.Fatal(err)
	}
	phrase, err := bip39.NewMnemonic(ent)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.e.v.Create(t.Name(), phrase, 2, nil, "fixture"); err != nil {
		t.Fatal(err)
	}
	return s
}
func TestKeepPriorVault(t *testing.T) {
	s := freshLocal(t)
	v := s.e.v
	ms := v.Meta()
	v.path = filepath.Dir(v.path)
	if v.SetMaster(ms[1].Address) == nil || v.Meta()[0].Kind != "master" {
		t.Error("failed save changed master")
	}
	if v.Rename(ms[0].Address, "changed") == nil || v.Meta()[0].Label != ms[0].Label {
		t.Error("failed save changed name")
	}
	if v.Derive(1, "local") == nil || len(v.Meta()) != 2 {
		t.Error("failed save added seat")
	}
	if v.Remove(ms[1].Address) == nil || len(v.Meta()) != 2 {
		t.Error("failed save dropped seat")
	}
}
func TestStaleVault(t *testing.T) {
	s := freshLocal(t)
	v := s.e.v
	other := NewVault(v.path)
	if err := other.Unlock(t.Name()); err != nil {
		t.Fatal(err)
	}
	if err := other.Derive(1, "terminal"); err != nil {
		t.Fatal(err)
	}
	if err := v.Rename(v.Meta()[0].Address, "newname"); err == nil || len(NewVault(v.path).Meta()) != 3 {
		t.Fatal("stale webpage overwrote newly imported wallets")
	}
}
func TestKeepUnreadableVault(t *testing.T) {
	name := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(name, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	v := NewVault(name)
	ent, _ := bip39.NewEntropy(128)
	p, _ := bip39.NewMnemonic(ent)
	if v.Create(t.Name(), p, 1, nil, "fixture") == nil {
		t.Fatal("overwrote invalid vault")
	}
}
func TestNoFalseHarvest(t *testing.T) {
	s := freshLocal(t)
	v := s.e.v
	w, _ := v.Wallet(common.HexToAddress(v.Meta()[1].Address))
	if s.e.g.tryClaims(context.Background(), w, false) {
		t.Fatal("claim cannot report success when no probes succeeded")
	}
}
func TestApprovalGuard(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	m := e.v.Meta()
	sn := Snapshot{Ready: true, Fee: 90, Updated: time.Now().Unix()}
	w := SeatView{SeatMeta: m[1], Stamina: 5, FT: 100, DAI: 1, Enrolled: true, RosterKnown: true, Delegation: "?"}
	sn.Seats = []SeatView{w}
	q := addrReq{Action: "teamPlay", Mode: "together", Size: 1, Rounds: 1, Addrs: []string{m[1].Address}}
	if _, err := planFor(q, m, sn, Settings{}); err == nil {
		t.Fatal("cannot preview unverified delegation as ready")
	}
}
func TestInvalidSubmissionGuard(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	e.snap = Snapshot{Ready: true, Fee: 90, Updated: time.Now().Unix()}
	q := `{"action":"transfer","addrs":["` + e.v.Meta()[1].Address + `"],"amount":"10"}`
	if r := hit(s, "preview", q); r.Code != 200 || s.pending == nil {
		t.Fatal(r.Code)
	}
	s.pending.expires = time.Now().Add(-time.Minute)
	ticket := s.pending.Ticket
	for i := 0; i < 2; i++ {
		if r := hit(s, "execute", `{"ticket":"`+ticket+`"}`); r.Code != 400 || e.Job() != nil || !strings.Contains(r.Body.String(), "过期") {
			t.Fatal("expired or replayed")
		}
	}
	if big18(1).Cmp(big.NewInt(1e18)) != 0 {
		t.Fatal("value")
	}
}
func TestUnknownValueAndScope(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	m := e.v.Meta()
	sn := Snapshot{Ready: true, Updated: time.Now().Unix(), Fee: 90, Seats: []SeatView{{SeatMeta: m[1], FT: 2, DAI: 1, Stamina: 12}}}
	q := addrReq{Action: "fund", Addrs: []string{m[1].Address}, FT: 10, Gas: 3}
	p, err := planFor(q, m, sn, Settings{})
	if err != nil || !strings.Contains(strings.Join(p.Notes, " "), "8 FT / 2 DAI") {
		t.Error("missing amount preview", err)
	}
	q.Action = "sweep"
	q.SweepFT = true
	sn.Seats[0].FT = -1
	if _, err := planFor(q, m, sn, Settings{}); err == nil {
		t.Error("unknown sweep value")
	}
	q.Action = "prepare"
	q.Addrs = []string{m[0].Address}
	if _, err := planFor(q, m, sn, Settings{}); err == nil {
		t.Error("disabled master must not be authorized by a bulk prepare")
	}
}
func TestPendingCanceledOnLocalVaultChange(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	e.snap = Snapshot{Ready: true, Fee: 90, Updated: time.Now().Unix()}
	q := `{"action":"transfer","addrs":["` + e.v.Meta()[1].Address + `"],"amount":"10"}`
	r := hit(s, "preview", q)
	if r.Code != 200 || s.pending == nil {
		t.Fatal(r.Code)
	}
	ticket := s.pending.Ticket
	other := NewVault(e.v.path)
	if err := other.Unlock(t.Name()); err != nil {
		t.Fatal(err)
	}
	if err := other.SetMaster(other.Meta()[1].Address); err != nil {
		t.Fatal(err)
	}
	if hit(s, "execute", `{"ticket":"`+ticket+`","password":"`+t.Name()+`"}`).Code == 200 {
		t.Fatal("outdated local authority")
	}
}
func TestDismissPreview(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	e.snap = Snapshot{Ready: true, Updated: time.Now().Unix(), Fee: 90}
	q := `{"action":"claim","addrs":["` + e.v.Meta()[1].Address + `"]}`
	if r := hit(s, "preview", q); r.Code != 200 || s.pending == nil {
		t.Fatal(r.Code)
	}
	ticket := s.pending.Ticket
	if r := hit(s, "dismiss", `{"ticket":"`+ticket+`"}`); r.Code != 200 || s.pending != nil {
		t.Fatal("cancel must invalidate confirmation", r.Code)
	}
}
func TestLocalMetadataSafety(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	ms := e.v.Meta()
	e.team = ms[1].Address
	for _, k := range []string{"remove", "master"} {
		if hit(s, "seat/"+k, `{"address":"`+ms[1].Address+`"}`).Code == 200 {
			t.Error("cannot drop the delegation management context before detaching")
		}
	}
	if len(e.v.Meta()) != 2 || e.v.Meta()[0].Kind != "master" {
		t.Error("vault changed despite attached team")
	}
}
func TestFailClosedEstimateAndAccounts(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	m := e.v.Meta()
	if x := e.ch.EstimateGas(context.Background(), FT, Arena, selJoinGame, 1500000); x != 0 {
		t.Error("gas estimate failed but would still sign")
	}
	m[1].Address = FT.Hex()
	e.v.file.Public = m
	if err := e.v.rebuildWallets(); err == nil {
		t.Error("incorrect local address/key pairing accepted")
	}
}
