package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// ---------- 日志环 ----------

type logLine struct {
	Seq int64  `json:"seq"`
	Msg string `json:"msg"`
}

type logRing struct {
	mu    sync.Mutex
	lines []logLine
	seq   int64
}

func (r *logRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ln := range bytes.Split(bytes.TrimRight(p, "\n"), []byte("\n")) {
		if len(ln) == 0 {
			continue
		}
		r.seq++
		r.lines = append(r.lines, logLine{r.seq, safeText(string(ln))})
	}
	if n := len(r.lines); n > 1000 {
		r.lines = append([]logLine(nil), r.lines[n-1000:]...)
	}
	return len(p), nil
}

func (r *logRing) Since(seq int64) ([]logLine, int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []logLine
	for _, l := range r.lines {
		if l.Seq > seq {
			out = append(out, l)
		}
	}
	return out, r.seq
}

// ---------- 设置 ----------

type Settings struct {
	MasterPlay bool    `json:"masterPlay"`
	Interval   int     `json:"interval"`  // 轮询间隔（秒）
	Rounds     int     `json:"rounds"`    // 每号目标场数
	FTTarget   float64 `json:"ftTarget"`  // 充 FT 补到
	GasTarget  float64 `json:"gasTarget"` // 充 gas(DAI) 补到
	SectStart  int     `json:"sectStart"` // 拜师起始宗门 0-23
}

func defaultSettings() Settings {
	return Settings{Interval: 15, Rounds: 1, FTTarget: 90, GasTarget: 0, SectStart: 1}
}

// ---------- 快照 ----------

type SeatView struct {
	Lineage     float64 `json:"lineage"`
	SectPay     float64 `json:"sectPay"`
	Stipend     float64 `json:"stipend"`
	Vest        float64 `json:"vest"`
	Mine        float64 `json:"mine"`
	Approved    float64 `json:"approved"`
	Banners     int64   `json:"banners"`
	Active      int64   `json:"active"`
	Delegation  string  `json:"delegation"`
	Enrolled    bool    `json:"enrolled"`
	RosterKnown bool    `json:"rosterKnown"`
	SeatMeta
	DAI        float64 `json:"dai"`
	FT         float64 `json:"ft"`
	Stamina    int64   `json:"stamina"`
	Games      int64   `json:"games"`
	InQueue    bool    `json:"inQueue"`
	HasJoined  bool    `json:"hasJoined"`
	Eligible   bool    `json:"eligible"`
	Master     string  `json:"master"`
	Sect       int64   `json:"sect"`
	Disciples  int64   `json:"disciples"`
	Claimable  float64 `json:"claimable"`
	Allowance  bool    `json:"allowance"`
	Err        string  `json:"err,omitempty"`
	HasKey     bool    `json:"hasKey"`
	IsMasterOf bool    `json:"isMasterOf"`
}

type Snapshot struct {
	Ready    bool       `json:"ready"`
	Err      string     `json:"err,omitempty"`
	Block    uint64     `json:"block"`
	GasGwei  float64    `json:"gasGwei"`
	GameID   string     `json:"gameId"`
	Waiting  string     `json:"waiting"`
	Fee      float64    `json:"fee"`
	ResetIn  int64      `json:"resetIn"`
	Updated  int64      `json:"updated"`
	Seats    []SeatView `json:"seats"`
	TotalFT  float64    `json:"totalFT"`
	TotalDAI float64    `json:"totalDAI"`
}

type Job struct {
	Kind    string    `json:"kind"`
	Started time.Time `json:"started"`
	Done    int       `json:"done"`
	Total   int       `json:"total"`
	Note    string    `json:"note"`
	cancel  context.CancelFunc
}

type Engine struct {
	team    string
	v       *Vault
	ch      *Chain
	g       *Game
	ring    *logRing
	dataDir string

	controlMu, refreshMu, initMu sync.Mutex
	mu                           sync.Mutex
	ready                        bool
	snap                         Snapshot
	viewEpoch                    uint64
	cancelView                   context.CancelFunc
	job                          *Job
	set                          Settings
}

func NewEngine(rpcs []string, dataDir string, ring *logRing) *Engine {
	ch := NewChain(rpcs, chainID)
	e := &Engine{v: NewVault(filepath.Join(dataDir, "keys.json")), ch: ch, g: NewGame(ch), ring: ring, dataDir: dataDir, set: defaultSettings()}
	e.loadSettings()
	if b, err := os.ReadFile(e.teamPath()); err == nil && common.IsHexAddress(string(b)) {
		e.team = string(b)
	}
	return e
}

func (e *Engine) settingsPath() string { return filepath.Join(e.dataDir, "settings.json") }

func (e *Engine) loadSettings() {
	if b, err := os.ReadFile(e.settingsPath()); err == nil {
		var s Settings
		if json.Unmarshal(b, &s) == nil {
			// Migrate legacy bulk defaults in memory only. Never rewrite a user file on load.
			if s.FTTarget == 1100 && s.GasTarget == .5 {
				s.FTTarget = 90
				s.GasTarget = 0
			}
			e.set = e.sanitize(s)
		}
	}
}

func (e *Engine) sanitize(s Settings) Settings {
	d := defaultSettings()
	if s.Interval < 3 || s.Interval > 600 {
		s.Interval = d.Interval
	}
	if s.Rounds < 1 || s.Rounds > 12 {
		s.Rounds = d.Rounds
	}
	if s.FTTarget < 0 || s.FTTarget > 1e6 {
		s.FTTarget = d.FTTarget
	}
	if s.GasTarget < 0 || s.GasTarget > 1000 {
		s.GasTarget = d.GasTarget
	}
	if s.SectStart < 0 || s.SectStart > 23 {
		s.SectStart = d.SectStart
	}
	return s
}

func (e *Engine) Settings() Settings { e.mu.Lock(); defer e.mu.Unlock(); return e.set }

func (e *Engine) SetSettings(s Settings) error {
	if e.sanitize(s) != s {
		return errors.New("设置无效：间隔 3–600、场数 1–12、宗门 0–23、FT 0–1000000、DAI 0–1000")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.job != nil {
		return errBusy
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err = writeLocal(e.settingsPath(), b); err != nil {
		return err
	}
	e.set = s
	return nil
}

func (e *Engine) Snapshot() Snapshot { e.mu.Lock(); defer e.mu.Unlock(); return e.snap }

func (e *Engine) Job() *Job {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.job == nil {
		return nil
	}
	j := *e.job
	return &j
}

// ---------- 链连接 / 刷新 ----------

func (e *Engine) ensure(ctx context.Context) error {
	e.initMu.Lock()
	defer e.initMu.Unlock()
	e.mu.Lock()
	ok := e.ready
	e.mu.Unlock()
	if ok {
		return nil
	}
	if err := e.ch.Dial(ctx); err != nil {
		return err
	}
	if err := e.g.Resolve(ctx); err != nil {
		return err
	}
	e.mu.Lock()
	e.ready = true
	e.mu.Unlock()
	return nil
}

func ftf(v *big.Int) float64 { return fdiv(v, 1e18) }

// Capture permission before starting the goroutine. A lock invalidates even queued requests.
func (e *Engine) manualView() context.Context {
	e.mu.Lock()
	defer e.mu.Unlock()
	return context.WithValue(context.Background(), viewKey{}, e.viewEpoch)
}

func (e *Engine) Refresh(ctx context.Context) {
	if !e.refreshMu.TryLock() {
		return
	}
	defer e.refreshMu.Unlock()
	requested, manual := ctx.Value(viewKey{}).(uint64)
	e.mu.Lock()
	epoch := e.viewEpoch
	if manual && requested != epoch {
		e.mu.Unlock()
		return
	}
	if e.ch.managed && e.v.Locked() && !manual {
		// A timer may expire a manual view, but must never refresh it over RPC.
		if e.snap.Updated == 0 || time.Now().Unix()-e.snap.Updated >= 300 {
			e.snap = e.lockedSnapshot()
		}
		e.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	e.cancelView = cancel
	e.mu.Unlock()
	defer func() { cancel(); e.mu.Lock(); e.cancelView = nil; e.mu.Unlock() }()
	sn := Snapshot{Updated: time.Now().Unix(), ResetIn: 86400 - time.Now().Unix()%86400}
	if err := e.ensure(ctx); err != nil {
		sn.Err = safeText(err.Error())
		e.mu.Lock()
		if e.viewEpoch != epoch {
			e.mu.Unlock()
			return
		}
		old := e.snap
		old.Ready, old.Err, old.Updated = false, sn.Err, sn.Updated
		e.snap = old
		e.mu.Unlock()
		return
	}
	sn.Ready = true
	if n, err := e.ch.BlockNumber(ctx); err == nil {
		sn.Block = n
	}
	e.ch.refreshGasPrice(ctx)
	sn.GasGwei = fdiv(e.ch.GasPrice(), 1e9)
	if id, err := e.g.CurrentGameID(ctx); err == nil {
		sn.GameID = id.String()
	}
	if w, err := e.g.WaitingCount(ctx); err == nil {
		sn.Waiting = w.String()
	}
	if f, err := e.g.EntryFee(ctx); err == nil {
		sn.Fee = ftf(f)
	}

	metas := e.v.Meta()
	if ctx.Err() != nil || (e.ch.managed && e.v.Locked() && !manual) {
		return
	}
	sn.Seats = e.loadSeats(ctx, metas, common.HexToAddress(e.teamID()))
	if ctx.Err() != nil || (e.ch.managed && e.v.Locked() && !manual) {
		return
	}
	for _, s := range sn.Seats {
		if s.FT >= 0 {
			sn.TotalFT += s.FT
		}
		if s.DAI >= 0 {
			sn.TotalDAI += s.DAI
		}
	}
	e.mu.Lock()
	if epoch == e.viewEpoch {
		e.snap = sn
	}
	e.mu.Unlock()
}

func bi(v *big.Int) int64 {
	if v == nil || !v.IsInt64() {
		return 0
	}
	return v.Int64()
}

// ---------- 作业调度 ----------

var errBusy = errors.New("已有任务在运行，先停止或等它结束")

func (e *Engine) startJob(kind string, total int, fn func(context.Context, *Job) error) error {
	return e.runJob(kind, total, false, fn)
}
func (e *Engine) runJob(kind string, total int, cleanup bool, fn func(ctx context.Context, j *Job) error) error {
	e.mu.Lock()
	if e.job != nil {
		e.mu.Unlock()
		return errBusy
	}
	if e.v.Locked() {
		e.mu.Unlock()
		return errors.New("密钥库已锁定，请先解锁")
	}
	ctx, cancel := context.WithCancel(context.Background())
	j := &Job{Kind: kind, Started: time.Now(), Total: total, cancel: cancel}
	e.job = j
	e.mu.Unlock()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("任务 %s 异常: %v", kind, r)
			}
			cancel()
			e.mu.Lock()
			e.job = nil
			e.mu.Unlock()
			e.Refresh(context.Background())
		}()
		connect := e.ensure
		if cleanup {
			connect = e.ch.Dial
		}
		if err := connect(ctx); err != nil {
			log.Printf("[%s] 链连接失败: %v", kind, err)
			return
		}
		log.Printf("[%s] 开始", kind)
		if err := fn(ctx, j); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("[%s] 出错: %v", kind, err)
		} else if errors.Is(ctx.Err(), context.Canceled) {
			log.Printf("[%s] 已停止", kind)
		} else {
			log.Printf("[%s] 完成", kind)
		}
	}()
	return nil
}

func (e *Engine) Stop() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.job == nil {
		return false
	}
	e.job.cancel()
	return true
}

func (e *Engine) progress(j *Job, done int, note string) {
	e.mu.Lock()
	j.Done, j.Note = done, note
	e.mu.Unlock()
}

func (e *Engine) wallets(addrs []string) ([]*Wallet, error) {
	var out []*Wallet
	for _, a := range addrs {
		w, ok := e.v.Wallet(common.HexToAddress(a))
		if !ok {
			return nil, fmt.Errorf("找不到账号 %s 的私钥", a)
		}
		out = append(out, w)
	}
	if len(out) == 0 {
		return nil, errors.New("没有选中账号")
	}
	return out, nil
}

func (e *Engine) master() (*Wallet, error) {
	for _, m := range e.v.Meta() {
		if m.Kind == "master" {
			if w, ok := e.v.Wallet(common.HexToAddress(m.Address)); ok {
				return w, nil
			}
		}
	}
	return nil, errors.New("没有设置主号")
}

// parallel 对每个钱包并发（不同地址 nonce 互不影响）。
func parallel(ws []*Wallet, n int, fn func(w *Wallet)) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, n)
	for _, w := range ws {
		wg.Add(1)
		go func(w *Wallet) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			fn(w)
		}(w)
	}
	wg.Wait()
}

// Play also applies the same local guardrails for Go callers.
func (e *Engine) Play(addrs []string, rounds int) error {
	if rounds < 1 || rounds > 12 || e.v == nil {
		return errors.New("检查账号与场数")
	}
	p, err := planFor(addrReq{Action: "play", Size: 24, Mode: "flexible", AutoClaim: true, Addrs: addrs, Rounds: rounds}, e.v.Meta(), e.Snapshot(), e.Settings())
	if err != nil {
		return err
	}
	return e.executePlan(p)
}

func (g *Game) roundStatus(c context.Context, addr common.Address, day *big.Int) (bool, uint64, error) {
	q, err := g.call(c, Arena, encode(selInQueue, wordAddr(addr)))
	if err != nil || len(q) != 32 || decUint(q, 0).BitLen() > 1 {
		return false, 0, errors.New("队列数据异常")
	}
	if decBool(q, 0) {
		return true, 0, nil
	}
	r, err := g.call(c, g.ledger.Banner, encode(selGamesOnDay, wordAddr(addr), wordUint(day)))
	if err != nil || len(r) != 32 || !decUint(r, 0).IsUint64() {
		return false, 0, errors.New("战绩数据异常")
	}
	return false, decUint(r, 0).Uint64(), nil
}

func big18(f float64) *big.Int {
	v, err := toWei(strconv.FormatFloat(f, 'f', -1, 64))
	if err != nil {
		return new(big.Int)
	}
	return v
}

func shortHex(s string) string {
	if len(s) > 12 {
		return strings.ToLower(s[:6]) + "…" + s[len(s)-4:]
	}
	return s
}
func writeLocal(name string, b []byte) error {
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".save-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if x := f.Close(); err == nil {
		err = x
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}

type viewKey struct{}

func (e *Engine) hideSnapshot() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.viewEpoch++
	if e.cancelView != nil {
		e.cancelView()
	}
	e.snap = e.lockedSnapshot()
}

func (e *Engine) lockedSnapshot() Snapshot {
	if len(e.ch.rpcs) == 0 {
		return Snapshot{Err: "离线只读 · 已锁定，不连接节点"}
	}
	return Snapshot{Err: "密钥库已锁定，未自动查询。手动刷新会向节点发送地址。"}
}
func (r *logRing) Clear() { r.mu.Lock(); defer r.mu.Unlock(); r.lines = nil }
