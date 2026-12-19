package main

import (
	"bufio"
	"crypto/ecdsa"
	"fmt"
	"os"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// Wallet 是一个本地账号：私钥只活在内存里，不落盘、不打印。
type Wallet struct {
	Key     *ecdsa.PrivateKey
	Address common.Address
}

func LoadWallets(path string) ([]*Wallet, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("打开 %s: %w", path, err)
	}
	defer f.Close()

	var out []*Wallet
	seen := map[common.Address]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, err := crypto.HexToECDSA(strings.TrimPrefix(line, "0x"))
		if err != nil {
			return nil, fmt.Errorf("%s 里有无效私钥: %w", path, err)
		}
		addr := crypto.PubkeyToAddress(key.PublicKey)
		if seen[addr] {
			continue
		}
		seen[addr] = true
		out = append(out, &Wallet{Key: key, Address: addr})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s 里没有有效私钥", path)
	}
	return out, nil
}
