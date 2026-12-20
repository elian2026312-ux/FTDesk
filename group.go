package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/ethereum/go-ethereum/common"
)

// Keep these handles for the lifetime of the process, including when the UI
// is locked. Never unlink a lock file: another process may already hold it.
type groupGuard struct {
	dir      string
	instance *os.File
	accounts map[common.Address]*os.File
}

func (g *groupGuard) close() {
	for _, f := range g.accounts {
		f.Close()
	}
	g.instance.Close()
}

func groupName(dir string) string {
	if filepath.Base(dir) == ".data" {
		dir = filepath.Dir(dir)
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return '_'
		}
		return r
	}, filepath.Base(dir))
}

func lockGroup(dir string) (*groupGuard, error) {
	if dir == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, errors.New("无法定位程序，请在账号组中运行编译好的 FTDesk")
		}
		exe, err = filepath.EvalSymlinks(exe)
		if err != nil {
			return nil, errors.New("无法确认程序位置")
		}
		dir = filepath.Join(filepath.Dir(exe), ".data")
	}
	abs, err := filepath.Abs(dir)
	if err != nil || os.MkdirAll(abs, 0700) != nil {
		return nil, errors.New("无法创建数据目录，请检查本地写入权限")
	}
	st, err := os.Lstat(abs)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("请使用真实的本地数据目录，不使用链接")
	}
	dir, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, errors.New("无法确认数据目录")
	}
	f, err := takeLock(filepath.Join(dir, ".instance.lock"))
	if err != nil {
		return nil, err
	}
	g := &groupGuard{dir: dir, instance: f, accounts: make(map[common.Address]*os.File)}
	for _, name := range []string{"keys.json", "settings.json", "ft-team.address"} {
		if fi, e := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(e) && (e != nil || !fi.Mode().IsRegular()) {
			g.close()
			return nil, errors.New("账号组含不可访问的文件或链接，已停止")
		}
	}
	return g, nil
}

func takeLock(path string) (*os.File, error) {
	invalid := errors.New("无法建立本机互斥锁，请检查目录、权限和本地文件系统")
	if st, e := os.Lstat(path); !os.IsNotExist(e) && (e != nil || !st.Mode().IsRegular()) {
		return nil, invalid
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, invalid
	}
	a, x := f.Stat()
	b, y := os.Lstat(path)
	if x != nil || y != nil || !a.Mode().IsRegular() || !os.SameFile(a, b) {
		f.Close()
		return nil, invalid
	}
	if err = tryExclusive(f); err != nil {
		f.Close()
		return nil, errors.New("账号组或相同地址正在使用，或系统无法加锁。请检查原终端；勿删锁文件或换端口重试")
	}
	return f, nil
}

// Also catch a copied store or partial overlap, including new derived seats.
// Hashes are local coordination identifiers, not anonymization. Use a private
// per-user directory, not the user's synced wallet folder.
func (g *groupGuard) claim(seats []SeatMeta) error {
	return g.claimOnSuccess(seats, func() error { return nil })
}

// Reserve new addresses before the write, but keep them only if it succeeds.
func (g *groupGuard) claimOnSuccess(seats []SeatMeta, write func() error) error {
	if g == nil || len(seats) == 0 {
		return write()
	}
	home, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(home) {
		return errors.New("无法定位本机用户锁目录")
	}
	dir := filepath.Join(home, "FTDesk-guards")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return errors.New("无法创建用户锁目录")
	}
	if fi, e := os.Lstat(dir); e != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("用户锁目录不可用")
	}
	pending := make(map[common.Address]*os.File)
	defer func() {
		for _, f := range pending {
			f.Close()
		}
	}()
	for _, s := range seats {
		if !common.IsHexAddress(s.Address) {
			return errors.New("密钥库地址格式异常，未启动")
		}
		a := common.HexToAddress(s.Address)
		if g.accounts[a] != nil || pending[a] != nil {
			continue
		}
		path := filepath.Join(dir, fmt.Sprintf("%x.lock", sha256.Sum256(a[:])))
		f, e := takeLock(path)
		if e != nil {
			return e
		}
		pending[a] = f
	}
	if err := write(); err != nil {
		return err
	}
	for a, f := range pending {
		g.accounts[a] = f
	}
	pending = nil
	return nil
}

// Called before publishing a loaded roster, either at startup or on reload.
func (v *Vault) joinGroup(g *groupGuard) error {
	if g == nil {
		return nil
	}
	if err := v.current(); err != nil {
		return err
	}
	if v.file != nil {
		if v.file.Version != 2 {
			return errors.New("仅支持 RC3 新库。旧库未改写，请保留原备份，在新目录重新导入")
		}
		if err := g.claim(v.file.Public); err != nil {
			return err
		}
	}
	v.guard = g
	return nil
}
