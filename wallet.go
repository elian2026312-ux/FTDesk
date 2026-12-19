package main

import (
	"crypto/ecdsa"
	"github.com/ethereum/go-ethereum/common"
)

// Only constructed from the locally unlocked vault.
type Wallet struct {
	Key     *ecdsa.PrivateKey
	Address common.Address
}
