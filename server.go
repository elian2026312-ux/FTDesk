package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

//go:embed public/index.html public/ui.js public/app.css public/app.js
var publicFS embed.FS

type Server struct {
	pending *deskPlan // controlMu serializes all mutations
	e       *Engine
	token   string
}

func (s *Server) fail(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
}

func (s *Server) ok(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": data})
}

func localHost(host string) bool {
	h := host
	if i := strings.LastIndex(host, ":"); i >= 0 && !strings.Contains(host[i:], "]") {
		h = host[:i]
	}
	switch strings.Trim(h, "[]") {
	case "127.0.0.1", "localhost", "::1", "":
		return true
	}
	return false
}

// guard：只接受本机访问、同源、带令牌的请求。
func (s *Server) guard(h func(http.ResponseWriter, *http.Request) error, write bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method := http.MethodGet
		if write {
			method = http.MethodPost
		}
		if r.Method != method {
			w.Header().Set("Allow", method)
			s.fail(w, 405, fmt.Errorf("只接受 %s", method))
			return
		}
		if !localHost(r.Host) {
			s.fail(w, 403, fmt.Errorf("只接受本机访问"))
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				s.fail(w, 403, fmt.Errorf("跨站请求被拒绝"))
				return
			}
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Token")), []byte(s.token)) != 1 {
			s.fail(w, 401, fmt.Errorf("访问令牌不对，请用启动时打印的地址打开页面"))
			return
		}
		if write && r.URL.Path != "/api/stop" {
			s.e.controlMu.Lock()
			defer s.e.controlMu.Unlock()
			if s.e.Job() != nil && r.URL.Path != "/api/refresh" {
				s.fail(w, 409, errBusy)
				return
			}
			if r.URL.Path != "/api/execute" && r.URL.Path != "/api/dismiss" && r.URL.Path != "/api/refresh" {
				s.pending = nil
			}
			switch r.URL.Path {
			case "/api/unlock", "/api/lock", "/api/reload", "/api/refresh", "/api/preview", "/api/check-team", "/api/settings":
			default:
				if s.e.v.Locked() {
					s.fail(w, 423, fmt.Errorf("密钥库已锁定"))
					return
				}
			}
			if r.URL.Path != "/api/refresh" {
				s.e.v.Touch()
			}
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if err := h(w, r); err != nil {
			s.fail(w, 400, err)
		}
	}
}

func body(r *http.Request, v any) error {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, v)
}

type addrReq struct {
	Action    string   `json:"action"`
	Size      int      `json:"size"`
	Mode      string   `json:"mode"`
	Amount    string   `json:"amount"`
	AutoClaim bool     `json:"autoClaim"`
	AutoSweep bool     `json:"autoSweep"`
	AutoGas   bool     `json:"autoGas"`
	TopUp     bool     `json:"topUp"`
	Addrs     []string `json:"addrs"`
	Rounds    int      `json:"rounds"`
	FT        float64  `json:"ft"`
	Gas       float64  `json:"gas"`
	SectStart int      `json:"sectStart"`
	SweepFT   bool     `json:"sweepFT"`
	SweepGas  bool     `json:"sweepGas"`
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	e := s.e
	mux.HandleFunc("/api/state", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		lines, seq := e.ring.Since(since)
		s.ok(w, map[string]any{
			"exists": e.v.Exists(), "locked": e.v.Locked(), "hasMnemonic": e.v.HasMnemonic(),
			"team": e.teamID(), "vaultPath": e.v.path, "contracts": map[string]string{"擂台": Arena.Hex(), "FT": FT.Hex(), "师承": Registry.Hex(), "归属": Vesting.Hex(), "DAI": DAI.Hex(), "数据视图": Views.Hex()}, "snap": e.Snapshot(), "job": e.Job(), "settings": e.Settings(),
			"logs": lines, "logSeq": seq, "meta": e.v.Meta(), "chainId": chainID,
		})
		return nil
	}, false))
	mux.HandleFunc("/api/unlock", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		var q struct {
			Password string `json:"password"`
		}
		if err := body(r, &q); err != nil {
			return err
		}
		if err := e.v.Unlock(q.Password); err != nil {
			return err
		}
		log.Printf("已解锁 %d 个账号 · 空闲 30 分钟上锁", len(e.v.Meta()))
		s.ok(w, nil)
		return nil
	}, true))
	mux.HandleFunc("/api/lock", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		if e.Job() != nil {
			return fmt.Errorf("任务运行中，先停止再锁定")
		}
		e.v.Lock()
		log.Print("密钥库已上锁")
		s.ok(w, nil)
		return nil
	}, true))
	mux.HandleFunc("/api/reload", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		if !e.v.Locked() {
			return fmt.Errorf("请先上锁再重新读取")
		}
		v := NewVault(e.v.path)
		if !v.Exists() {
			return fmt.Errorf("未找到有效密钥文件")
		}
		e.v.mu.Lock()
		e.v.file = v.file
		e.v.revision = v.revision
		e.v.mu.Unlock()
		log.Printf("已重读本地名册 · %d 个账号", len(v.Meta()))
		go e.Refresh(context.Background())
		s.ok(w, true)
		return nil
	}, true))
	mux.HandleFunc("/api/refresh", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		go e.Refresh(context.Background())
		s.ok(w, true)
		return nil
	}, true))
	mux.HandleFunc("/api/derive", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		var q struct {
			Start *int   `json:"start"`
			Count int    `json:"count"`
			Label string `json:"label"`
		}
		if err := body(r, &q); err != nil {
			return err
		}
		if err := e.v.deriveFrom(q.Start, q.Count, q.Label); err != nil {
			return err
		}
		go e.Refresh(context.Background())
		s.ok(w, nil)
		return nil
	}, true))
	mux.HandleFunc("/api/seat/rename", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		var q struct{ Address, Label string }
		if err := body(r, &q); err != nil {
			return err
		}
		if err := e.v.Rename(q.Address, q.Label); err != nil {
			return err
		}
		s.ok(w, nil)
		return nil
	}, true))
	mux.HandleFunc("/api/seat/master", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		var q struct{ Address string }
		if err := body(r, &q); err != nil {
			return err
		}
		if e.teamID() != "" {
			return fmt.Errorf("请先撤销委托并断开队伍，再切换主号")
		}
		if err := e.v.SetMaster(q.Address); err != nil {
			return err
		}
		s.ok(w, nil)
		return nil
	}, true))
	mux.HandleFunc("/api/seat/remove", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		var q struct{ Address string }
		if err := body(r, &q); err != nil {
			return err
		}
		if e.Job() != nil {
			return fmt.Errorf("任务运行中，不能删除账号")
		}
		if e.teamID() != "" {
			return fmt.Errorf("请先撤销委托并断开队伍，再移除账号")
		}
		if err := e.v.Remove(q.Address); err != nil {
			return err
		}
		go e.Refresh(context.Background())
		s.ok(w, nil)
		return nil
	}, true))
	mux.HandleFunc("/api/settings", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		var q Settings
		if err := body(r, &q); err != nil {
			return err
		}
		if err := e.SetSettings(q); err != nil {
			return err
		}
		s.ok(w, e.Settings())
		return nil
	}, true))
	mux.HandleFunc("/api/check-team", s.guard(s.checkTeam, true))
	mux.HandleFunc("/api/preview", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		var q addrReq
		if err := body(r, &q); err != nil {
			return err
		}
		p, err := planFor(q, e.v.Meta(), e.Snapshot(), e.Settings())
		if err != nil {
			return err
		}
		if err := e.teamPreview(r.Context(), &p); err != nil {
			return err
		}
		if !e.v.Locked() {
			p.Ticket = rand.Text()
			p.expires = time.Now().Add(60 * time.Second)
			s.pending = &p
		}
		s.ok(w, p)
		return nil
	}, true))
	mux.HandleFunc("/api/dismiss", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		var q struct {
			Ticket string `json:"ticket"`
		}
		if err := body(r, &q); err != nil {
			return err
		}
		if s.pending != nil && q.Ticket == s.pending.Ticket {
			s.pending = nil
		}
		s.ok(w, true)
		return nil
	}, true))
	mux.HandleFunc("/api/execute", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		p := s.pending
		s.pending = nil
		var q struct {
			Ticket string `json:"ticket"`
		}
		if err := body(r, &q); err != nil {
			return err
		}
		if p == nil || q.Ticket == "" || q.Ticket != p.Ticket || time.Now().After(p.expires) || p.day != time.Now().Unix()/86400 {
			return fmt.Errorf("确认已过期，请重新预览")
		}
		if err := e.executePlan(*p); err != nil {
			return err
		}
		s.ok(w, true)
		return nil
	}, true))
	mux.HandleFunc("/api/stop", s.guard(func(w http.ResponseWriter, r *http.Request) error {
		s.ok(w, e.Stop())
		return nil
	}, true))
	mux.HandleFunc("/api/", http.NotFound)
	sub, _ := fs.Sub(publicFS, "public")
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		http.FileServer(http.FS(sub)).ServeHTTP(w, r)
	}))
	return mux
}

func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}

func dataRoot() string {
	cwd, _ := os.Getwd()
	exe, err := os.Executable()
	if err != nil || strings.Contains(exe, "go-build") {
		return cwd
	}
	return filepath.Dir(exe)
}

// runWeb 启动本地网页版。
func runWeb(rpcs []string, addr, dataDir string, noOpen bool) {
	if dataDir == "" {
		dataDir = dataRoot() + "/.data"
	}
	ring := &logRing{}
	log.SetFlags(log.Ltime)
	log.SetOutput(io.MultiWriter(os.Stderr, ring))

	e := NewEngine(rpcs, dataDir, ring)
	tok := make([]byte, 16)
	rand.Read(tok)
	s := &Server{e: e, token: hex.EncodeToString(tok)}

	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" && host != "::1" && host != "localhost" {
		log.Fatal("仅允许有效的回环地址")
	}
	// Never silently move the same vault to a second port when a copy is already running.
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("端口被占用或无法监听：请核实旧版任务并退出旧版，不要多开。%v", err)
	}
	// 后台刷新 + 空闲自动锁定
	go func() {
		t := time.NewTicker(time.Duration(e.Settings().Interval) * time.Second)
		for range t.C {
			t.Reset(time.Duration(e.Settings().Interval) * time.Second)
			go e.Refresh(context.Background())
			e.controlMu.Lock()
			if !e.v.Locked() && e.Job() == nil && e.v.IdleFor() > 30*time.Minute {
				e.v.Lock()
				log.Printf("空闲 30 分钟，密钥库已自动锁定")
			}
			e.controlMu.Unlock()
		}
	}()
	go e.Refresh(context.Background())

	u := fmt.Sprintf("http://%s/?t=%s", ln.Addr().String(), s.token)
	log.Print("凌烟阁决 · 网页版已启动 · 仅本机访问")
	if noOpen {
		fmt.Fprintln(os.Stderr, u)
	}
	log.Printf("数据目录：%s（keys.json 为加密密钥库）", dataDir)
	if !noOpen {
		openBrowser(u)
	}
	srv := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.Serve(ln))
}
