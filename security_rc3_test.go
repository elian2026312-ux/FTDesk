package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"math/big"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRC3LockSession(t *testing.T) {
	s := freshLocal(t)
	prev := s.token
	if hit(s, "lock", "{}").Code != 200 || s.token == prev || s.token == "" {
		t.Fatal("manual lock did not change session")
	}
	prev = s.token
	q, _ := json.Marshal(map[string]string{"password": t.Name()})
	if hit(s, "unlock", string(q)).Code != 200 || s.token == prev {
		t.Fatal("unlock session rotation")
	}
}
func TestRC3Recheck(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	e.snap = Snapshot{Ready: true, Fee: 90, Updated: time.Now().Unix()}
	a := e.v.Meta()[1].Address
	if hit(s, "preview", fmt.Sprintf(`{"action":"transfer","amount":"90","addrs":[%q]}`, a)).Code != 200 || s.pending == nil {
		t.Fatal("valid preview")
	}
	r := hit(s, "execute", fmt.Sprintf(`{"ticket":%q}`, s.pending.Ticket))
	if r.Code == 200 || !strings.Contains(r.Body.String(), "密码") || s.pending != nil {
		t.Fatal("no independent password check")
	}
}
func TestRC3RoleIntegrity(t *testing.T) {
	v := freshLocal(t).e.v
	v.Lock()
	var f vaultFile
	raw, _ := os.ReadFile(v.path)
	if json.Unmarshal(raw, &f) != nil {
		t.Fatal("fixture")
	}
	f.Public[0].Kind = "member"
	f.Public[1].Kind = "master"
	data, _ := json.Marshal(f)
	if os.WriteFile(v.path, data, 0600) != nil {
		t.Fatal("fixture")
	}
	other := NewVault(v.path)
	if other.Unlock(t.Name()) == nil || !other.Locked() {
		t.Fatal("role mismatch accepted")
	}
}
func TestRC3ReadonlyBackend(t *testing.T) {
	s := freshLocal(t)
	s.e.ch.readOnly = true
	ctx := context.Background()
	if s.e.ch.Send(ctx, nil) == nil {
		t.Fatal("read-only send")
	}
	if s.e.executePlan(deskPlan{}) == nil {
		t.Fatal("read-only plan")
	}
	if ok, _, msg := s.e.g.sendCall(ctx, nil, common.Address{}, nil); ok || !strings.Contains(msg, "只读") {
		t.Fatal("read-only sign")
	}
	if _, err := s.e.teamTx(ctx, nil, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "只读") {
		t.Fatal("team")
	}
	if err := s.e.change7702(ctx, deskPlan{}, nil, nil); err == nil || !strings.Contains(err.Error(), "只读") {
		t.Fatal("auth")
	}
}
func TestRC3MaxCommitment(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	e.snap = Snapshot{Ready: true, Fee: 90, Updated: time.Now().Unix()}
	r := hit(s, "preview", fmt.Sprintf(`{"action":"transfer","amount":"6481","addrs":[%q]}`, e.v.Meta()[1].Address))
	if r.Code == 200 || s.pending != nil {
		t.Fatal("over-budget task produced ticket")
	}
}
func TestRC3ManagedRejectNoPlan(t *testing.T) {
	e := freshLocal(t).e
	e.ch.managed = true
	m, _ := e.master()
	_, _, msg := e.g.sendCall(context.Background(), m, FT, encode(selFTTransfer, wordAddr(Arena), wordUint64(1)))
	if !strings.Contains(msg, "确认范围") {
		t.Fatal("no signing perimeter", msg)
	}
}
func TestRC3IdleBound(t *testing.T) {
	s := freshLocal(t)
	s.e.v.touched = time.Now().Add(-6 * time.Minute)
	s.pending = &deskPlan{}
	r := hit(s, "refresh", "{}")
	if r.Code != 401 || s.pending != nil || !s.e.v.Locked() || s.token != "" {
		t.Fatal("stale session")
	}
}
func TestRC3NoNewGrant(t *testing.T) {
	s := freshLocal(t)
	s.e.ch.managed = true
	s.e.snap = Snapshot{Ready: true, Fee: 90, Updated: time.Now().Unix()}
	r := hit(s, "preview", `{"action":"deploy"}`)
	if r.Code != 200 || s.pending != nil || !strings.Contains(r.Body.String(), "暂停") {
		t.Fatal("deployment ticket not fenced")
	}
}
func TestRC3NoBlindMutation(t *testing.T) {
	for _, op := range []string{"seat/master", "seat/remove", "check-team"} {
		s := freshLocal(t)
		s.e.team = common.HexToAddress("0x123").Hex()
		q := `{"address":""}`
		if op != "check-team" {
			s.e.team = ""
			q = fmt.Sprintf(`{"address":%q}`, s.e.v.Meta()[1].Address)
		}
		if hit(s, op, q).Code == 200 {
			t.Error("changed without authentication or on-chain checks", op)
		}
	}
}
func TestRC3RecoveryPreview(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	var lookups atomic.Int32
	srv := testRPC(t, func(in readMsg) any {
		if in.Method == "eth_chainId" {
			return hexutil.EncodeUint64(chainID)
		}
		if in.Method == "eth_sendRawTransaction" {
			t.Error("preview sent a transaction")
		}
		lookups.Add(1)
		return nil
	})
	defer srv.Close()
	e.ch.rpcs = []string{srv.URL}
	e.snap = Snapshot{Ready: true, Fee: 90, Updated: time.Now().Unix()}
	a := e.v.Meta()[1].Address
	for _, act := range []string{"clearArena", "revoke", "clearTeam"} {
		lookups.Store(0)
		q := fmt.Sprintf(`{"action":%q,"addrs":[%q],"recovery":"0x0000000000000000000000000000000000001234"}`, act, a)
		if act == "clearArena" {
			q = fmt.Sprintf(`{"action":"clearArena","addrs":[%q]}`, a)
		}
		r := hit(s, "preview", q)
		if lookups.Load() == 0 || act == "clearArena" && !strings.Contains(r.Body.String(), "擂台额度未知") {
			t.Error("did not reach failed on-chain read", act, r.Code)
		}
		if r.Code == 200 || s.pending != nil || strings.Contains(r.Body.String(), "未知操作") || strings.Contains(r.Body.String(), "请先载入") {
			t.Error("recovery should read chain directly before any ticket", act, r.Body.String())
		}
	}
}
func TestRC3NoExcessAllowance(t *testing.T) {
	srv := testRPC(t, func(in readMsg) any {
		switch in.Method {
		case "eth_chainId":
			return hexutil.EncodeUint64(chainID)
		case "eth_call":
			return hexutil.Encode(wordUint(whole(91)))
		default:
			t.Error(in.Method)
			return nil
		}
	})
	defer srv.Close()
	g := NewGame(NewChain([]string{srv.URL}, chainID))
	g.ch.managed = true
	if g.approveFT(context.Background(), throwaway7702(t), entryFee) {
		t.Fatal("large allowance accepted")
	}
}
func TestRC3LockQuiet(t *testing.T) {
	s := freshLocal(t)
	s.e.v.Lock()
	s.e.ch.managed = true
	s.e.Refresh(context.Background())
	if !strings.Contains(s.e.Snapshot().Err, "锁定") {
		t.Error("locked engine attempted network")
	}
}
func TestRC3ManualSnapshotLifecycle(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	e.v.Lock()
	e.ch.managed = true
	e.ch.readOnly = true
	var reads atomic.Int32
	srv := testRPC(t, func(msg readMsg) any {
		reads.Add(1)
		switch msg.Method {
		case "eth_chainId":
			return hexutil.EncodeUint64(chainID)
		case "eth_getCode":
			return "0x"
		case "eth_blockNumber", "eth_gasPrice", "eth_getBalance":
			return "0xa"
		case "eth_call":
			return hexutil.Encode(wordUint64(1))
		default:
			t.Error(msg.Method)
			return nil
		}
	})
	defer srv.Close()
	e.ch.rpcs = []string{srv.URL}
	e.ready = true
	e.g.day0 = big.NewInt(1)
	if err := e.ch.Dial(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := hit(s, "refresh", "{}"); r.Code != 200 {
		t.Fatal(r.Code)
	}
	for i := 0; i < 200 && !e.Snapshot().Ready; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	sn := e.Snapshot()
	if !sn.Ready || len(sn.Seats) != 2 {
		t.Fatal("manual refresh missing", sn.Err)
	}
	before := reads.Load()
	e.Refresh(context.Background())
	if !e.Snapshot().Ready || len(e.Snapshot().Seats) != 2 || reads.Load() != before {
		t.Error("timer erased or refreshed a manual view")
	}
	e.refreshMu.Lock()
	e.mu.Lock()
	e.snap.Updated = time.Now().Add(-6 * time.Minute).Unix()
	e.mu.Unlock()
	e.refreshMu.Unlock()
	e.Refresh(context.Background())
	if e.Snapshot().Ready || len(e.Snapshot().Seats) != 0 || reads.Load() != before {
		t.Fatal("manual view did not expire quietly")
	}
	stale := e.manualView()
	e.hideSnapshot()
	e.Refresh(stale)
	e.Refresh(context.Background())
	if e.Snapshot().Ready || len(e.Snapshot().Seats) > 0 || reads.Load() != before {
		t.Fatal("private data survived lock")
	}
}

func TestRC3LockDuringManualRead(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	e.ch.managed = true
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := testRPC(t, func(msg readMsg) any {
		switch msg.Method {
		case "eth_chainId":
			return hexutil.EncodeUint64(chainID)
		case "eth_blockNumber":
			started <- struct{}{}
			<-release
			return "0xa"
		case "eth_call":
			return hexutil.Encode(wordUint64(1))
		case "eth_getCode":
			return "0x"
		default:
			return "0xa"
		}
	})
	defer srv.Close()
	e.ch.rpcs = []string{srv.URL}
	e.ready = true
	e.g.day0 = big.NewInt(1)
	if err := e.ch.Dial(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := hit(s, "refresh", "{}"); r.Code != 200 {
		t.Fatal(r.Code)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("read did not start")
	}
	r := hit(s, "lock", "{}")
	close(release)
	e.refreshMu.Lock()
	defer e.refreshMu.Unlock()
	if r.Code != 200 || !e.v.Locked() || e.Snapshot().Ready || len(e.Snapshot().Seats) > 0 {
		t.Fatal("request started before locking republished private data")
	}
}

func TestRC3NoPrivateLog(t *testing.T) {
	r := new(logRing)
	r.Write([]byte("rpc https://example.invalid/private-route?a=123 #start=sample-only"))
	a, _ := r.Since(0)
	if len(a) != 1 || strings.Contains(a[0].Msg, "private-route") || strings.Contains(a[0].Msg, "sample-only") {
		t.Fatal("private route logged")
	}
}
func TestRC3NoReplayOfTransfer(t *testing.T) {
	s := freshLocal(t)
	ms := s.e.v.Meta()
	a, b := common.HexToAddress(ms[0].Address), common.HexToAddress(ms[1].Address)
	sc := scopeFor(s.e, deskPlan{query: addrReq{Action: "transfer", Amount: "1"}, Master: ms[0].Address, Addrs: []string{ms[1].Address}, Counts: []int{1}, day: time.Now().Unix() / 86400, confirmed: true})
	ctx := context.Background()
	tx := types.NewTx(&types.LegacyTx{To: &FT, Gas: 21000, GasPrice: whole(0), Data: encode(selFTTransfer, wordAddr(b), wordUint(whole(1)))})
	if x := sc.charge(ctx, a, tx); x != nil {
		t.Fatal(x)
	}
	if sc.charge(ctx, a, tx) == nil {
		t.Fatal("duplicate transfer approved")
	}
}

func TestRC3GasPerBeneficiaryRound(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	ms := e.v.Meta()
	a, b := common.HexToAddress(ms[0].Address), common.HexToAddress(ms[1].Address)
	sc := scopeFor(e, deskPlan{query: addrReq{Action: "play", Mode: "flexible", AutoGas: true}, Master: a.Hex(), Addrs: []string{b.Hex()}, Counts: []int{2}, day: time.Now().Unix() / 86400, confirmed: true})
	move := func(to common.Address, pass int, nonce uint64, amount int64) error {
		ctx := context.Background()
		if pass != 0 {
			ctx = context.WithValue(ctx, gasRoundKey{}, gasRound{to, pass})
		}
		tx := types.NewTx(&types.LegacyTx{To: &DAI, Nonce: nonce, Gas: 21000, GasPrice: big.NewInt(1), Data: encode(selFTTransfer, wordAddr(b), wordUint(big.NewInt(amount)))})
		return sc.charge(ctx, a, tx)
	}
	if move(b, 1, 0, 30_000_000_000_000_000) != nil || move(b, 1, 1, 20_000_000_000_000_000) != nil {
		t.Fatal("split under cap denied")
	}
	if move(b, 1, 2, 1) == nil {
		t.Fatal("allowed more than 0.05 DAI in one round")
	}
	if move(a, 2, 2, 1) == nil || move(b, 0, 2, 1) == nil || move(b, 3, 2, 1) == nil {
		t.Fatal("missing, wrong or extra round allowed")
	}
	if x := move(b, 2, 2, 50_000_000_000_000_000); x != nil {
		t.Fatal("new round lost its budget", x)
	}
	if move(b, 1, 3, 1) == nil || move(b, 2, 3, 1) == nil {
		t.Fatal("reused round cap")
	}
}
func TestRC3RevalidateGrantAtPayment(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	ms := e.v.Meta()
	a, b := common.HexToAddress(ms[0].Address), common.HexToAddress(ms[1].Address)
	var partial atomic.Bool
	serve := func(in readMsg) any {
		switch in.Method {
		case "eth_chainId":
			return hexutil.EncodeUint64(chainID)
		case "eth_blockNumber":
			return "0xa"
		case "eth_getBlockByNumber":
			return snapshotBlock{Number: 10, Hash: common.HexToHash("0xabc")}
		case "eth_getTransactionCount":
			return "0x0"
		case "eth_getCode":
			var id common.Address
			json.Unmarshal(in.Params[0], &id)
			if id == FT {
				return "0x01"
			}
			return "0x"
		case "eth_call":
			var q struct{ Input, Data string }
			json.Unmarshal(in.Params[0], &q)
			d := common.FromHex(q.Input + q.Data)
			if len(d) < 4 {
				return nil
			}
			switch string(d[:4]) {
			case string(selFTBalanceOf):
				return hexutil.Encode(wordUint(whole(40)))
			case string(selFTAllowance):
				if partial.Load() {
					return hexutil.Encode(wordUint(whole(74)))
				}
				return hexutil.Encode(wordUint(whole(75)))
			case string(selEntryFee):
				return hexutil.Encode(wordUint(entryFee))
			case string(selRewardLedger):
				return hexutil.Encode(wordAddr(Registry))
			case string(selArenaClaimable):
				return hexutil.Encode(wordUint(whole(15)))
			}
		}
		t.Errorf("unexpected read %s", in.Method)
		return nil
	}
	one, two := testRPC(t, serve), testRPC(t, serve)
	defer one.Close()
	defer two.Close()
	e.ch.rpcs = []string{one.URL, two.URL}
	e.ch.managed = true
	e.g.ledger.Reward = Registry
	ctx := context.Background()
	if err := e.ch.Dial(ctx); err != nil {
		t.Fatal(err)
	}
	sc := scopeFor(e, deskPlan{query: addrReq{Action: "play", Mode: "flexible", TopUp: true}, Master: a.Hex(), Addrs: []string{b.Hex()}, Counts: []int{1}, day: time.Now().Unix() / 86400, confirmed: true})
	tx := types.NewTx(&types.LegacyTx{To: &FT, Gas: 21000, GasPrice: big.NewInt(1), Data: encode(selFTTransfer, wordAddr(b), wordUint(whole(50)))})
	if err := sc.checkPeers(ctx, a, tx); err != nil {
		t.Fatal("exact grant rejected", err)
	}
	partial.Store(true)
	if sc.checkPeers(ctx, a, tx) == nil {
		t.Fatal("allowance fell while waiting for payment, was not rechecked")
	}
}

func TestRC3SecondRPC(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	ms := e.v.Meta()
	a := common.HexToAddress(ms[1].Address)
	e.g.ledger.Reward = common.HexToAddress("0x223")
	srv := testRPC(t, func(in readMsg) any {
		switch in.Method {
		case "eth_chainId":
			return hexutil.EncodeUint64(chainID)
		case "eth_getCode":
			return "0x"
		case "eth_getTransactionCount":
			return "0x0"
		}
		return nil
	})
	defer srv.Close()
	e.ch.rpcs = []string{srv.URL}
	e.ch.managed = true
	sc := scopeFor(e, deskPlan{query: addrReq{Action: "claim"}, Master: ms[0].Address, Addrs: []string{ms[1].Address}, Counts: []int{1}, day: time.Now().Unix() / 86400, confirmed: true})
	ctx := context.WithValue(context.Background(), scopeKey{}, sc)
	tx := types.NewTx(&types.LegacyTx{To: &e.g.ledger.Reward, Gas: 50000, Data: selClaimArenaRew})
	if err := e.ch.beforeSign(ctx, a, tx); err == nil || !strings.Contains(err.Error(), "节点") {
		t.Fatal("single RPC trusted for dynamic claim", err)
	}
}
func TestRC3CrossCheckAndClear(t *testing.T) {
	for _, mode := range []string{"ok", "mismatch", "pending", "still-authorized", "bad-confirm"} {
		t.Run(mode, func(t *testing.T) {
			s := freshLocal(t)
			e := s.e
			who := e.v.Meta()[1].Address
			var sent atomic.Int32
			var hash atomic.Value
			serve := func(peer bool) func(readMsg) any {
				return func(in readMsg) any {
					switch in.Method {
					case "eth_chainId":
						return hexutil.EncodeUint64(chainID)
					case "eth_blockNumber":
						return "0xa"
					case "eth_getBlockByNumber":
						return snapshotBlock{Number: 10, Hash: common.HexToHash("0xabc")}
					case "eth_getTransactionCount":
						if peer && mode == "pending" {
							return "0x1"
						}
						return "0x0"
					case "eth_gasPrice":
						return "0x2cb417800"
					case "eth_estimateGas":
						return "0x12000"
					case "eth_getBalance":
						return "0xde0b6b3a7640000"
					case "eth_getCode":
						var id common.Address
						json.Unmarshal(in.Params[0], &id)
						if id == FT {
							return "0x01"
						}
						return "0x"
					case "eth_call":
						var q struct{ Input, Data string }
						json.Unmarshal(in.Params[0], &q)
						d := common.FromHex(q.Input + q.Data)
						if len(d) < 4 {
							return nil
						}
						if string(d[:4]) == string(selFTApprove) {
							return hexutil.Encode(wordUint64(1))
						}
						if string(d[:4]) != string(selFTAllowance) {
							return nil
						}
						if peer && mode == "mismatch" {
							return hexutil.Encode(wordUint64(7))
						}
						if sent.Load() > 0 && mode != "still-authorized" {
							return hexutil.Encode(wordUint64(0))
						}
						return hexutil.Encode(wordUint(whole(101)))
					case "eth_sendRawTransaction":
						var raw string
						json.Unmarshal(in.Params[0], &raw)
						var tx types.Transaction
						if tx.UnmarshalBinary(common.FromHex(raw)) != nil || peer || tx.To() == nil || *tx.To() != FT || string(tx.Data()) != string(encode(selFTApprove, wordAddr(Arena), wordUint64(0))) {
							t.Error("unexpected send")
							return nil
						}
						hash.Store(tx.Hash())
						sent.Add(1)
						return tx.Hash()
					case "eth_getTransactionReceipt":
						return &types.Receipt{TxHash: hash.Load().(common.Hash), Status: 1, BlockNumber: big.NewInt(10), Logs: []*types.Log{}, GasUsed: 55000, CumulativeGasUsed: 55000}
					}
					t.Error(in.Method)
					return nil
				}
			}
			a, b := testRPC(t, serve(false)), testRPC(t, serve(true))
			defer a.Close()
			defer b.Close()
			e.ch = NewChain([]string{a.URL, b.URL}, chainID)
			e.ch.managed = true
			e.g = NewGame(e.ch)
			e.refreshMu.Lock()
			defer e.refreshMu.Unlock()
			if hit(s, "preview", fmt.Sprintf(`{"action":"clearArena","addrs":[%q]}`, who)).Code != 200 || s.pending == nil {
				t.Fatal("should not require a healthy game snapshot for clearing")
			}
			plan := *s.pending
			if mode == "bad-confirm" {
				r := hit(s, "execute", fmt.Sprintf(`{"ticket":%q,"password":%q}`, plan.Ticket, t.Name()+"x"))
				if r.Code == 200 || s.pending != nil || e.Job() != nil || sent.Load() != 0 {
					t.Fatal("bad confirmation accepted")
				}
				return
			}
			plan.confirmed = true
			w, _ := e.v.Wallet(common.HexToAddress(who))
			ctx := context.WithValue(context.Background(), scopeKey{}, scopeFor(e, plan))
			x := e.g.clearArena(ctx, w)
			expected := int32(0)
			if mode == "ok" || mode == "still-authorized" {
				expected = 1
			}
			if sent.Load() != expected || (x == nil) != (mode == "ok") {
				t.Fatalf("incorrect outcome: sends %d, err %v", sent.Load(), x)
			}
		})
	}
}
func TestRC3DailyBoundary(t *testing.T) {
	day := time.Now().Unix() / 86400
	r, x := (reserved{}).add(day, whole(dailyFT), whole(dailyDAI), dailyFT, dailyDAI)
	if x != nil {
		t.Fatal(x)
	}
	for _, v := range [][2]int64{{1, 0}, {0, 1}} {
		if _, x = r.add(day, big.NewInt(v[0]), big.NewInt(v[1]), dailyFT, dailyDAI); x == nil {
			t.Fatal("overage")
		}
	}
	if _, x := r.add(day-1, whole(0), whole(0), dailyFT, dailyDAI); x == nil {
		t.Fatal("time rollback accepted")
	}
	if _, x := r.add(day+1, whole(1), whole(1), dailyFT, dailyDAI); x != nil {
		t.Fatal(x)
	}
}
func TestRC3BadLegacyData(t *testing.T) {
	s := freshLocal(t)
	v := s.e.v
	v.Lock()
	raw, _ := os.ReadFile(v.path)
	var f vaultFile
	json.Unmarshal(raw, &f)
	f.Version = 1
	b, _ := json.Marshal(f)
	os.WriteFile(v.path, b, 0600)
	legacy := NewVault(v.path)
	if legacy.Unlock(t.Name()) == nil || !legacy.Locked() {
		t.Fatal("legacy unlocked")
	}
	now, _ := os.ReadFile(v.path)
	if string(now) != string(b) {
		t.Fatal("legacy overwritten")
	}
}
func TestRC3LimitAuthAndIdle(t *testing.T) {
	s := freshLocal(t)
	s.e.v.Lock()
	for range 3 {
		if hit(s, "unlock", `{}`).Code == 200 {
			t.Fatal("empty password accepted")
		}
	}
	q := fmt.Sprintf(`{"password":%q}`, t.Name())
	if hit(s, "unlock", q).Code == 200 {
		t.Fatal("cooldown ignored")
	}
	s.cooldown = time.Now().Add(-time.Second)
	if hit(s, "unlock", q).Code != 200 {
		t.Fatal("cooldown never expires")
	}
	s.e.v.touched = time.Now().Add(-6 * time.Minute)
	s.e.job = &Job{}
	s.lockIdle()
	if s.e.v.Locked() {
		t.Fatal("locked mid-job")
	}
	s.e.job = nil
	s.lockIdle()
	if !s.e.v.Locked() {
		t.Fatal("idle not locked")
	}
}
func TestRC3ScopeOffTarget(t *testing.T) {
	s := freshLocal(t)
	e := s.e
	ms := e.v.Meta()
	m, _ := e.master()
	w, _ := e.v.Wallet(common.HexToAddress(ms[1].Address))
	sc := scopeFor(e, deskPlan{query: addrReq{Action: "transfer", Amount: "1"}, Master: ms[0].Address, Addrs: []string{ms[1].Address}, Counts: []int{1}, day: time.Now().Unix() / 86400, confirmed: true})
	ctx := context.Background()
	tx := func(a common.Address, n int64) *types.Transaction {
		return types.NewTx(&types.LegacyTx{To: &FT, Gas: 21000, GasPrice: whole(0), Data: encode(selFTTransfer, wordAddr(a), wordUint(whole(n)))})
	}
	a := tx(w.Address, 1)
	b := tx(Arena, 1)
	if sc.charge(ctx, m.Address, b) == nil || sc.charge(ctx, m.Address, tx(w.Address, 2)) == nil || sc.charge(ctx, w.Address, a) == nil || sc.charge(ctx, m.Address, a) != nil {
		t.Fatal("recipient, amount or sender not constrained")
	}
	sign := func(x *types.Transaction) *types.Transaction {
		z, err := types.SignTx(x, types.NewEIP155Signer(big.NewInt(chainID)), m.Key)
		if err != nil {
			t.Fatal(err)
		}
		return z
	}
	if sc.consume(sign(b)) == nil || sc.consume(sign(a)) != nil || sc.consume(sign(a)) == nil {
		t.Fatal("wrong or duplicate signed payload")
	}
}
func TestRC3UntrustedMutation(t *testing.T) {
	s := freshLocal(t)
	a := s.e.v.Meta()[1].Address
	for _, k := range []string{"remove", "master"} {
		if hit(s, "seat/"+k, fmt.Sprintf(`{"address":%q,"password":%q}`, a, t.Name())).Code == 200 {
			t.Fatal("changed without chain check")
		}
	}
	if len(s.e.v.Meta()) != 2 || s.e.v.Meta()[0].Kind != "master" {
		t.Fatal("metadata changed")
	}
}
func TestRC3LockedPreviewOffline(t *testing.T) {
	s := freshLocal(t)
	s.e.v.Lock()
	s.e.ch.managed = true
	s.e.ch.readOnly = true
	s.e.Refresh(context.Background())
	if !strings.Contains(s.e.Snapshot().Err, "离线") {
		t.Error("offline not distinct")
	}
}
func TestRC3NoOldUnlockSession(t *testing.T) {
	s := freshLocal(t)
	s.e.v.Lock()
	s.e.ch.managed = true
	s.e.ch.readOnly = false
	old := s.token
	r := hit(s, "unlock", fmt.Sprintf(`{"password":%q}`, t.Name()))
	if r.Code != 200 || s.token == old {
		t.Fatal("token unchanged")
	}
	req := httptest.NewRequest("POST", "http://127.0.0.1/api/lock", strings.NewReader("{}"))
	req.Header.Set("X-Token", old)
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, req)
	if w.Code != 401 || s.e.v.Locked() {
		t.Fatal("old token allowed")
	}
}
func TestRC3RecoveryBoundToAddress(t *testing.T) {
	s := freshLocal(t)
	ms := s.e.v.Meta()
	p, x := planFor(addrReq{Action: "revoke", Recovery: ms[1].Address, Addrs: []string{ms[1].Address}}, ms, Snapshot{}, Settings{})
	if x == nil && p.detached() {
		t.Fatal("wallet was accepted as its own recovery target")
	}
}
func TestRC3NonemptyGrantDeniedBeforeTopUp(t *testing.T) {
	s := freshLocal(t)
	ms := s.e.v.Meta()
	snap := Snapshot{Ready: true, Updated: time.Now().Unix(), Fee: 90, Seats: []SeatView{{SeatMeta: ms[1], Stamina: 1, DAI: 1, FT: 5, Approved: 100}}}
	q := addrReq{Action: "play", Mode: "flexible", Size: 1, Rounds: 1, Addrs: []string{ms[1].Address}, TopUp: true}
	if _, x := planFor(q, ms, snap, Settings{}); x == nil {
		t.Error("should refuse oversized approval before offering top-up")
	}
}
func TestRC3ViewsClearOnLock(t *testing.T) {
	s := freshLocal(t)
	s.e.ch.managed = true
	s.e.ring.Write([]byte("fixture private line"))
	if hit(s, "lock", "{}").Code != 200 {
		t.Fatal("lock")
	}
	if strings.Contains(hit(s, "state", "").Body.String(), "fixture private line") {
		t.Fatal("log survived session rotation")
	}
}
func TestRC3CorruptFields(t *testing.T) {
	s := freshLocal(t)
	v := s.e.v
	v.Lock()
	var f vaultFile
	raw, _ := os.ReadFile(v.path)
	json.Unmarshal(raw, &f)
	f.Nonce += "!"
	bad, _ := json.Marshal(f)
	os.WriteFile(v.path, bad, 0600)
	if NewVault(v.path).Unlock(t.Name()) == nil {
		t.Fatal("ignored invalid encoded fields")
	}
}
