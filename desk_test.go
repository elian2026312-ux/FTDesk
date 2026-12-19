package main

import (
	"context"
	"encoding/json"
	"github.com/tyler-smith/go-bip39"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func deskServer(t *testing.T) *Server {
	t.Helper()
	return &Server{e: NewEngine(nil, t.TempDir(), &logRing{}), token: "sample"}
}
func hit(s *Server, route, body string) *httptest.ResponseRecorder {
	method := "POST"
	if body == "" {
		method = "GET"
	}
	req := httptest.NewRequest(method, "http://127.0.0.1/api/"+route, strings.NewReader(body))
	req.Header.Set("X-Token", s.token)
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, req)
	return w
}
func TestLockedControls(t *testing.T) {
	s := deskServer(t)
	v := s.e.v
	v.touched = time.Now().Add(-31 * time.Minute)
	if hit(s, "state", "").Code != http.StatusOK || v.IdleFor() < 30*time.Minute {
		t.Fatal("自动刷新阻止空闲上锁")
	}
	r := hit(s, "seat/master", `{}`)
	if !strings.Contains(r.Body.String(), "锁定") {
		t.Fatal(r.Body.String())
	}
	var body map[string]any
	json.Unmarshal(hit(s, "state", "").Body.Bytes(), &body)
	if !strings.Contains(hit(s, "state", "").Body.String(), "keys.json") {
		t.Fatal("missing vault path")
	}
	if _, err := os.Stat(filepath.Join(s.e.dataDir, "keys.json")); !os.IsNotExist(err) {
		t.Fatal("unexpected wallet")
	}
}
func TestOfflineVault(t *testing.T) {
	s := deskServer(t)
	v := s.e.v
	ent, _ := bip39.NewEntropy(128)
	phrase, _ := bip39.NewMnemonic(ent)
	pw := t.Name()
	if err := v.Create(pw, phrase, 1, nil, "test"); err != nil {
		t.Fatal(err)
	}
	if r := hit(s, "derive", `{"start":6,"count":2,"label":"新"}`); r.Code != 200 || v.Meta()[1].Index != 6 {
		t.Fatal("指定派生序号未生效", r.Code)
	}
	if r := hit(s, "derive", `{"start":6,"count":2}`); r.Code != 200 || len(v.Meta()) != 3 {
		t.Fatal("派生应去重")
	}
	master := v.Meta()[0].Address
	if v.SetMaster("bad") == nil || v.Meta()[0].Kind != "master" || v.Remove(master) == nil {
		t.Fatal("主号不能丢失")
	}
	if hit(s, "reload", "{}").Code == 200 {
		t.Fatal("不可覆盖解锁态")
	}
	v.Lock()
	if hit(s, "reload", "{}").Code != 200 || len(v.Meta()) != 3 || !v.Locked() {
		t.Fatal("重新读取")
	}
	if err := v.Unlock(pw); err != nil {
		t.Fatal(err)
	}
}
func TestConfirmPreview(t *testing.T) {
	s := deskServer(t)
	e := s.e
	ent, _ := bip39.NewEntropy(128)
	phrase, _ := bip39.NewMnemonic(ent)
	if err := e.v.Create(t.Name(), phrase, 2, nil, "test"); err != nil {
		t.Fatal(err)
	}
	e.snap = Snapshot{Ready: true, Updated: time.Now().Unix(), Fee: 90}
	a := e.v.Meta()[1].Address
	q := `{"action":"transfer","addrs":["` + a + `"],"amount":"10.000001"}`
	e.v.Lock()
	w := hit(s, "preview", q)
	if w.Code != 200 || strings.Contains(w.Body.String(), `"ticket"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := e.v.Unlock(t.Name()); err != nil {
		t.Fatal(err)
	}
	w = hit(s, "preview", q)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"ticket"`) {
		t.Fatal(w.Code)
	}
	if hit(s, "execute", `{"ticket":"not-authorized"}`).Code == 200 || hit(s, "fund", q).Code == 200 || e.Job() != nil {
		t.Fatal("unconfirmed execution")
	}
}
func TestTeamBoundaries(t *testing.T) {
	s := deskServer(t)
	e := s.e
	ent, _ := bip39.NewEntropy(128)
	phrase, _ := bip39.NewMnemonic(ent)
	if err := e.v.Create(t.Name(), phrase, 2, nil, "t"); err != nil {
		t.Fatal(err)
	}
	e.snap = Snapshot{Ready: true, Updated: time.Now().Unix(), Fee: 90}
	a := e.v.Meta()[1].Address
	if r := hit(s, "preview", `{"action":"delegate","addrs":["`+a+`"]}`); r.Code == 200 {
		t.Fatal("must refuse missing or untrusted team")
	}
	if hit(s, "check-team", `{"address":"bad"}`).Code != 400 {
		t.Fatal("invalid address")
	}
	if hit(s, "check-team", `{"address":""}`).Code != 200 {
		t.Fatal("detach")
	}
	if r := hit(s, "preview", `{"action":"deploy"}`); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
}
func TestSettingsRollback(t *testing.T) {
	s := deskServer(t)
	e := s.e
	before := e.Settings()
	if err := os.Mkdir(e.settingsPath(), 0700); err != nil {
		t.Fatal(err)
	}
	n := before
	n.MasterPlay = true
	if e.SetSettings(n) == nil || e.Settings() != before {
		t.Fatal("failed save must not silently enable master")
	}
}
func TestSettingsReject(t *testing.T) {
	s := deskServer(t)
	if hit(s, "settings", `{"rounds":-4,"ftTarget":0}`).Code == 200 {
		t.Fatal("invalid settings silently saved")
	}
}
func TestInvalidRPCData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any
			Method string
		}
		json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		result := "0x"
		if req.Method == "eth_chainId" {
			result = "0x1a3a"
		}
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	defer server.Close()
	c := NewChain([]string{server.URL}, chainID)
	g := NewGame(c)
	g.day0 = big.NewInt(1)
	ctx := context.Background()
	if _, err := g.EntryFee(ctx); err == nil {
		t.Fatal("empty fee")
	}
	if g.ftBalance(ctx, Arena) != nil {
		t.Fatal("empty FT")
	}
	if _, err := g.PlayerState(ctx, Arena); err == nil {
		t.Fatal("empty state")
	}
	if _, err := g.masterOf(ctx, Arena); err == nil {
		t.Fatal("empty registry")
	}
}
