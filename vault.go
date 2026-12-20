package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/tyler-smith/go-bip32"
	"github.com/tyler-smith/go-bip39"
	"golang.org/x/crypto/scrypt"
)

// 本地加密密钥库：scrypt 派生密钥 + AES-256-GCM。
// 公开部分（地址/名称/角色）不加密，锁定状态下页面也能看余额；私钥与助记词只在密文里。

type SeatMeta struct {
	Address string `json:"address"`
	Label   string `json:"label"`
	Kind    string `json:"kind"`  // master | member
	Index   int    `json:"index"` // 助记词派生序号，-1 = 导入私钥
}

type secretSeat struct {
	Address string `json:"address"`
	Key     string `json:"key"`
}

type secretBlob struct {
	Used     reserved     `json:"used"`
	Mnemonic string       `json:"mnemonic,omitempty"`
	Seats    []secretSeat `json:"seats"`
}

type vaultFile struct {
	Version int        `json:"version"`
	N       int        `json:"n"`
	R       int        `json:"r"`
	P       int        `json:"p"`
	Salt    string     `json:"salt"`
	Nonce   string     `json:"nonce"`
	Cipher  string     `json:"cipher"`
	Public  []SeatMeta `json:"public"`
}

type Vault struct {
	guard    *groupGuard
	revision [32]byte
	mu       sync.Mutex
	path     string
	file     *vaultFile
	key      []byte
	secrets  *secretBlob
	wallets  map[common.Address]*Wallet
	touched  time.Time
}

func NewVault(path string) *Vault {
	v := &Vault{path: path}
	v.load()
	return v
}

func (v *Vault) load() {
	b, err := os.ReadFile(v.path)
	if err != nil {
		return
	}
	var f vaultFile
	if json.Unmarshal(b, &f) == nil && f.Cipher != "" {
		v.file = &f
		v.revision = sha256.Sum256(b)
	}
}

func (v *Vault) Exists() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.file == nil && v.guard == nil {
		v.load()
	}
	return v.file != nil
}
func (v *Vault) Locked() bool { v.mu.Lock(); defer v.mu.Unlock(); return v.key == nil }

func (v *Vault) Meta() []SeatMeta {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.file == nil {
		return nil
	}
	return append([]SeatMeta(nil), v.file.Public...)
}

func (v *Vault) HasMnemonic() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.secrets != nil && v.secrets.Mnemonic != ""
}

func (v *Vault) Touch() { v.mu.Lock(); v.touched = time.Now(); v.mu.Unlock() }
func (v *Vault) IdleFor() time.Duration {
	v.mu.Lock()
	defer v.mu.Unlock()
	return time.Since(v.touched)
}

func (v *Vault) Wallet(addr common.Address) (*Wallet, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	w, ok := v.wallets[addr]
	return w, ok
}

func (v *Vault) deriveKey(pw string, f *vaultFile, salt []byte) ([]byte, error) {
	if f.Version != 2 || f.N != 1<<15 || f.R != 8 || f.P != 1 || len(salt) != 16 {
		return nil, errors.New("仅支持 RC3 密钥库，旧库未改写。请保留原备份，在新目录导入")
	}
	return scrypt.Key([]byte(pw), salt, f.N, f.R, f.P, 32)
}

func (v *Vault) seal() error {
	plain, err := json.Marshal(v.secrets)
	if err != nil {
		return err
	}
	defer clear(plain)
	aad, err := json.Marshal(v.file.Public)
	if err != nil {
		return err
	}
	blk, err := aes.NewCipher(v.key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(blk)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	v.file.Nonce = hex.EncodeToString(nonce)
	v.file.Cipher = hex.EncodeToString(gcm.Seal(nil, nonce, plain, aad))
	return v.persist()
}

// Compare the encrypted file before writes; stale pages must not discard a CLI import.
func (v *Vault) current() error {
	st, err := os.Lstat(v.path)
	if os.IsNotExist(err) && v.revision == ([32]byte{}) {
		return nil
	}
	if err != nil || !st.Mode().IsRegular() || v.revision == ([32]byte{}) {
		return errors.New("密钥库已存在、不可读或已移动，禁止覆盖")
	}
	raw, err := os.ReadFile(v.path)
	if err != nil || sha256.Sum256(raw) != v.revision {
		return errors.New("密钥库已变化，请上锁并重新读取")
	}
	return nil
}
func (v *Vault) persist() error {
	return v.guard.claimOnSuccess(v.file.Public, v.writeVault)
}

func (v *Vault) writeVault() error {
	if err := os.MkdirAll(filepath.Dir(v.path), 0700); err != nil {
		return err
	}
	lock := v.path + ".writing"
	guard, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("正在写入或目录不可写；请勿同时修改密钥库")
	}
	defer os.Remove(lock)
	guard.Close()
	if err = v.current(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v.file, "", "  ")
	if err != nil {
		return err
	}
	if err = writeLocal(v.path, b); err != nil {
		return err
	}
	v.revision = sha256.Sum256(b)
	return nil
}

func (v *Vault) rebuildWallets() error {
	ws := map[common.Address]*Wallet{}
	invalid := errors.New("加密钱包与名册不一致，请从备份核对")
	if len(v.secrets.Seats) != len(v.file.Public) {
		return invalid
	}
	for _, s := range v.secrets.Seats {
		k, err := crypto.HexToECDSA(strings.TrimPrefix(s.Key, "0x"))
		if err != nil {
			return err
		}
		a := crypto.PubkeyToAddress(k.PublicKey)
		if ws[a] != nil || !strings.EqualFold(a.Hex(), s.Address) {
			return invalid
		}
		ws[a] = &Wallet{Key: k, Address: a}
	}
	seen := map[common.Address]bool{}
	for _, m := range v.file.Public {
		a := common.HexToAddress(m.Address)
		if !common.IsHexAddress(m.Address) || ws[a] == nil || seen[a] {
			return invalid
		}
		seen[a] = true
	}
	v.wallets = ws
	return nil
}

// Create 新建密钥库。mnemonic 与 keys 至少给一个；mnemonic 会派生 count 个（序号 0 为主号）。
func (v *Vault) Create(password, mnemonic string, count int, keys []string, label string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.file != nil {
		return errors.New("密钥库已存在")
	}
	if err := v.current(); err != nil {
		return err
	}
	if utf8.RuneCountInString(strings.TrimSpace(password)) < 12 {
		return errors.New("密码至少 12 个字符")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	f := &vaultFile{Version: 2, N: 1 << 15, R: 8, P: 1, Salt: hex.EncodeToString(salt)}
	key, err := v.deriveKey(password, f, salt)
	if err != nil {
		return err
	}
	v.file, v.key, v.secrets = f, key, &secretBlob{}
	if label == "" {
		label = "凌烟阁"
	}
	fail := func(e error) error { v.file, v.key, v.secrets, v.wallets = nil, nil, nil, nil; return e }
	if m := normalizeMnemonic(mnemonic); m != "" {
		if !bip39.IsMnemonicValid(m) {
			return fail(errors.New("助记词无效"))
		}
		v.secrets.Mnemonic = m
		if count < 1 {
			count = 1
		}
		if err := v.deriveLocked(0, count, label); err != nil {
			return fail(err)
		}
	}
	for _, k := range keys {
		if strings.TrimSpace(k) == "" {
			continue
		}
		if err := v.importLocked(k, ""); err != nil {
			return fail(err)
		}
	}
	if len(v.secrets.Seats) == 0 {
		return fail(errors.New("需要助记词或私钥"))
	}
	if err := v.rebuildWallets(); err != nil {
		return fail(err)
	}
	v.touched = time.Now()
	if err := v.seal(); err != nil {
		return fail(err)
	}
	return nil
}

func normalizeMnemonic(m string) string { return strings.Join(strings.Fields(strings.ToLower(m)), " ") }

func (v *Vault) deriveLocked(start, count int, label string) error {
	seed := bip39.NewSeed(v.secrets.Mnemonic, "")
	master, err := bip32.NewMasterKey(seed)
	if err != nil {
		return err
	}
	k := master
	for _, p := range []uint32{44 | bip32.FirstHardenedChild, 60 | bip32.FirstHardenedChild, bip32.FirstHardenedChild, 0} {
		if k, err = k.NewChildKey(p); err != nil {
			return err
		}
	}
	for i := start; i < start+count; i++ {
		child, err := k.NewChildKey(uint32(i))
		if err != nil {
			return err
		}
		pk, err := crypto.ToECDSA(child.Key)
		if err != nil {
			return err
		}
		addr := crypto.PubkeyToAddress(pk.PublicKey).Hex()
		if v.hasAddr(addr) {
			continue
		}
		kind, name := "member", fmt.Sprintf("%s %d", label, i)
		if len(v.file.Public) == 0 {
			kind, name = "master", label+" 主号"
		}
		v.file.Public = append(v.file.Public, SeatMeta{Address: addr, Label: name, Kind: kind, Index: i})
		v.secrets.Seats = append(v.secrets.Seats, secretSeat{Address: addr, Key: hex.EncodeToString(crypto.FromECDSA(pk))})
	}
	return nil
}

func (v *Vault) hasAddr(a string) bool {
	for _, s := range v.file.Public {
		if strings.EqualFold(s.Address, a) {
			return true
		}
	}
	return false
}

func (v *Vault) importLocked(hexKey, label string) error {
	pk, err := crypto.HexToECDSA(strings.TrimPrefix(strings.TrimSpace(hexKey), "0x"))
	if err != nil {
		return errors.New("私钥无效")
	}
	addr := crypto.PubkeyToAddress(pk.PublicKey).Hex()
	if v.hasAddr(addr) {
		return nil
	}
	kind := "member"
	if len(v.file.Public) == 0 {
		kind = "master"
	}
	if label == "" {
		label = "导入 " + addr[:8]
	}
	v.file.Public = append(v.file.Public, SeatMeta{Address: addr, Label: label, Kind: kind, Index: -1})
	v.secrets.Seats = append(v.secrets.Seats, secretSeat{Address: addr, Key: hex.EncodeToString(crypto.FromECDSA(pk))})
	return nil
}

func (v *Vault) Unlock(password string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.file == nil {
		return errors.New("还没有密钥库")
	}
	if err := v.current(); err != nil {
		return err
	}
	salt, err := hex.DecodeString(v.file.Salt)
	if err != nil {
		return err
	}
	key, err := v.deriveKey(password, v.file, salt)
	if err != nil {
		return err
	}
	blk, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(blk)
	nonce, x := hex.DecodeString(v.file.Nonce)
	ct, y := hex.DecodeString(v.file.Cipher)
	if x != nil || y != nil || len(ct) < gcm.Overhead() || len(nonce) != gcm.NonceSize() {
		clear(key)
		return errors.New("密钥文件格式错误")
	}
	aad, err := json.Marshal(v.file.Public)
	if err != nil {
		return err
	}
	plain, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		clear(key)
		return errors.New("密码错误或名册完整性校验失败")
	}
	defer clear(plain)
	var s secretBlob
	if err := json.Unmarshal(plain, &s); err != nil {
		clear(key)
		return err
	}
	v.key, v.secrets = key, &s
	if err := v.rebuildWallets(); err != nil {
		clear(key)
		v.key, v.secrets, v.wallets = nil, nil, nil
		return err
	}
	v.touched = time.Now()
	return nil
}

func (v *Vault) Lock() {
	v.mu.Lock()
	defer v.mu.Unlock()
	for i := range v.key {
		v.key[i] = 0
	}
	v.key, v.secrets, v.wallets = nil, nil, nil
}

func (v *Vault) mutate(fn func() error) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return errors.New("密钥库已锁定，请先解锁")
	}
	if err := v.current(); err != nil {
		return err
	}
	before, prior, ws, touched := v.file, v.secrets, v.wallets, v.touched
	f, s := *before, *prior
	f.Public = append([]SeatMeta(nil), before.Public...)
	s.Seats = append([]secretSeat(nil), prior.Seats...)
	v.file = &f
	v.secrets = &s
	committed := false
	defer func() {
		if !committed {
			v.file, v.secrets, v.wallets, v.touched = before, prior, ws, touched
		}
	}()
	if err := fn(); err != nil {
		return err
	}
	if err := v.rebuildWallets(); err != nil {
		return err
	}
	v.touched = time.Now()
	if err := v.seal(); err != nil {
		return err
	}
	committed = true
	return nil
}

// Derive 继续从已保存的助记词派生 count 个账号。
func (v *Vault) Derive(count int, label string) error { return v.deriveFrom(nil, count, label) }
func (v *Vault) deriveFrom(start *int, count int, label string) error {
	if label == "" {
		label = "凌烟阁"
	}
	return v.mutate(func() error {
		if v.secrets.Mnemonic == "" {
			return errors.New("这个密钥库没有保存助记词")
		}
		next := 0
		for _, s := range v.file.Public {
			if s.Index >= next {
				next = s.Index + 1
			}
		}
		if count < 1 || count > 200 {
			return errors.New("数量 1-200")
		}
		if start != nil {
			next = *start
		}
		if next < 0 || next > 1000000 {
			return errors.New("起始序号须为 0 到 1000000")
		}
		return v.deriveLocked(next, count, label)
	})
}

func (v *Vault) ImportKey(hexKey, label string) error {
	return v.mutate(func() error { return v.importLocked(hexKey, label) })
}

func (v *Vault) Rename(addr, label string) error {
	return v.mutate(func() error {
		label = strings.TrimSpace(label)
		if label == "" || len([]rune(label)) > 64 {
			return errors.New("名称要求 1–64 字")
		}
		for i := range v.file.Public {
			if strings.EqualFold(v.file.Public[i].Address, addr) {
				v.file.Public[i].Label = label
				return nil
			}
		}
		return errors.New("账号不存在")
	})
}
func (v *Vault) SetMaster(addr string) error {
	return v.mutate(func() error {
		if !v.hasAddr(addr) {
			return errors.New("账号不存在")
		}
		for i, m := range v.file.Public {
			v.file.Public[i].Kind = "member"
			if strings.EqualFold(m.Address, addr) {
				v.file.Public[i].Kind = "master"
			}
		}
		return nil
	})
}

func (v *Vault) Remove(addr string) error {
	return v.mutate(func() error {
		for _, s := range v.file.Public {
			if strings.EqualFold(s.Address, addr) && s.Kind == "master" {
				return errors.New("请先改设另一个主号")
			}
		}
		pub := v.file.Public[:0:0]
		for _, s := range v.file.Public {
			if !strings.EqualFold(s.Address, addr) {
				pub = append(pub, s)
			}
		}
		if len(pub) == len(v.file.Public) {
			return errors.New("账号不存在")
		}
		sec := v.secrets.Seats[:0:0]
		for _, s := range v.secrets.Seats {
			if !strings.EqualFold(s.Address, addr) {
				sec = append(sec, s)
			}
		}
		v.file.Public, v.secrets.Seats = pub, sec
		return nil
	})
}

// PreviewMnemonic 只返回助记词第 0 个地址，用于导入时让用户核对（不返回任何密钥）。
func PreviewMnemonic(mnemonic string) (string, error) {
	m := normalizeMnemonic(mnemonic)
	if !bip39.IsMnemonicValid(m) {
		return "", errors.New("助记词无效")
	}
	master, err := bip32.NewMasterKey(bip39.NewSeed(m, ""))
	if err != nil {
		return "", err
	}
	k := master
	for _, p := range []uint32{44 | bip32.FirstHardenedChild, 60 | bip32.FirstHardenedChild, bip32.FirstHardenedChild, 0, 0} {
		if k, err = k.NewChildKey(p); err != nil {
			return "", err
		}
	}
	pk, err := crypto.ToECDSA(k.Key)
	if err != nil {
		return "", err
	}
	return crypto.PubkeyToAddress(pk.PublicKey).Hex(), nil
}

// Reauthenticate without replacing live signers or refreshing an unrelated job.
func (v *Vault) recheckPassword(pw string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.file == nil || v.key == nil || pw == "" {
		return errors.New("请再次输入本机密钥库密码")
	}
	if err := v.current(); err != nil {
		return err
	}
	salt, err := hex.DecodeString(v.file.Salt)
	if err != nil {
		return errors.New("密钥库异常")
	}
	k, err := v.deriveKey(pw, v.file, salt)
	if err != nil {
		return err
	}
	defer clear(k)
	if subtle.ConstantTimeCompare(k, v.key) != 1 {
		return errors.New("密码错误，确认单作废")
	}
	return nil
}
