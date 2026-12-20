package main

import (
	"bytes"
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
)

func TestPortableGroupState(t *testing.T) {
	s := deskServer(t)
	s.e.dataDir = filepath.Join(t.TempDir(), "示例组 A", ".data")
	if !strings.Contains(hit(s, "state", "").Body.String(), `"group":"示例组 A"`) {
		t.Error("not showing the active group")
	}
}

func TestImportRefusesForeignStore(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "keys.json"), []byte(`{"version":1,"cipher":"old"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runImport(dir); err == nil || !strings.Contains(err.Error(), "旧库") {
		t.Fatal("expected refusal before asking for a password")
	}
}

func isolatedUser(t *testing.T) {
	t.Helper()
	d := t.TempDir()
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "AppData", "APPDATA", "USERPROFILE"} {
		t.Setenv(k, d)
	}
}

func TestPortableLockLifetime(t *testing.T) {
	isolatedUser(t)
	d := t.TempDir()
	a, err := lockGroup(d)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := lockGroup(filepath.Join(d, ".")); err == nil {
		b.close()
		t.Fatal("same directory was not excluded")
	}
	if err := runImport(d); err == nil || !strings.Contains(err.Error(), "正在使用") {
		t.Error("import accepted while group is running")
	}
	b, err := lockGroup(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	a.close()
	again, err := lockGroup(d)
	if err != nil {
		t.Fatal(err)
	}
	again.close()
}

func portableVault(t *testing.T) (*Vault, *groupGuard) {
	t.Helper()
	g, err := lockGroup(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	v := NewVault(filepath.Join(g.dir, "keys.json"))
	if err = v.joinGroup(g); err != nil {
		g.close()
		t.Fatal(err)
	}
	return v, g
}

func TestPortableOverlapBeforeWrite(t *testing.T) {
	isolatedUser(t)
	key := func() string {
		k, err := crypto.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		return hex.EncodeToString(crypto.FromECDSA(k))
	}
	a, ga := portableVault(t)
	b, gb := portableVault(t)
	defer gb.close()
	shared := key()
	if err := a.Create(t.Name(), "", 0, []string{key(), shared}, "A"); err != nil {
		t.Fatal(err)
	}
	a.Lock()
	if err := b.Create(t.Name(), "", 0, []string{key()}, "B"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(b.path)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.ImportKey(shared, "duplicate"); err == nil || !strings.Contains(err.Error(), "正在使用") {
		t.Fatal("accepted overlap")
	}
	after, err := os.ReadFile(b.path)
	if err != nil || !bytes.Equal(before, after) || len(b.Meta()) != 1 {
		t.Fatal("overlap changed wallet")
	}
	copy := NewVault(a.path)
	if copy.joinGroup(gb) == nil {
		t.Fatal("copied roster allowed")
	}
	ga.close()
	if err = b.ImportKey(shared, "after exit"); err != nil {
		t.Fatal(err)
	}
}

func TestPortableWriteFailureReleasesNewLocks(t *testing.T) {
	isolatedUser(t)
	a, ga := portableVault(t)
	defer ga.close()
	b, gb := portableVault(t)
	defer gb.close()

	// Derive the same addresses in an unguarded fixture for B to import.
	fixture := freshLocal(t).e.v
	if err := fixture.Derive(1, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := a.Create(t.Name(), fixture.secrets.Mnemonic, 1, nil, "A"); err != nil {
		t.Fatal(err)
	}
	seats := fixture.secrets.Seats
	original := []string{seats[0].Key}
	fresh := []string{seats[1].Key, seats[2].Key}
	fixture.Lock()
	before, err := os.ReadFile(a.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.path+".writing", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.Derive(2, "new"); err == nil || !strings.Contains(err.Error(), "正在写入") {
		t.Fatalf("expected a write conflict, got %v", err)
	}
	after, err := os.ReadFile(a.path)
	if err != nil || !bytes.Equal(before, after) || len(a.Meta()) != 1 {
		t.Fatal("failed write changed the vault or roster")
	}
	if err := b.Create(t.Name(), "", 0, original, "B"); err == nil || !strings.Contains(err.Error(), "正在使用") {
		t.Fatalf("A lost its original lock: %v", err)
	}
	if err := b.Create(t.Name(), "", 0, fresh, "B"); err != nil {
		t.Fatalf("A retained locks for rolled-back addresses: %v", err)
	}
	if err := os.Remove(a.path + ".writing"); err != nil {
		t.Fatal(err)
	}
	if err := a.Derive(2, "retry"); err == nil || !strings.Contains(err.Error(), "正在使用") {
		t.Fatalf("retry did not respect B's committed locks: %v", err)
	}
}

func TestPortableFallback(t *testing.T) {
	l, err := listenDesk("127.0.0.1:0", false)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	addr := l.Addr().String()
	if fixed, err := listenDesk(addr, false); err == nil {
		fixed.Close()
		t.Fatal("explicit port changed")
	}
	next, err := listenDesk(addr, true)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if next.Addr().String() == addr || !next.Addr().(*net.TCPAddr).IP.IsLoopback() {
		t.Error("unexpected fallback")
	}
	if fail, err := listenDesk("0.0.0.0:0", true); err == nil {
		fail.Close()
		t.Error("non-loopback fallback")
	}
}

func TestPortableRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "unrelated")
	if err := os.WriteFile(target, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".instance.lock", "keys.json", "settings.json", "ft-team.address"} {
		sub, err := os.MkdirTemp(dir, "case")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.Symlink(target, filepath.Join(sub, name)); err != nil {
			t.Skip("symlink creation unavailable")
		}
		if g, e := lockGroup(sub); e == nil {
			g.close()
			t.Fatal("followed link", name)
		}
	}
	if b, e := os.ReadFile(target); e != nil || string(b) != "unchanged" {
		t.Fatal("changed target")
	}
}
