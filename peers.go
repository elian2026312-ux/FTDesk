package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var errPeers = errors.New("两个不同节点未能核实同一区块、交易序号或合约状态，已停止")

func openNode(ctx context.Context, raw string) (*ethclient.Client, error) {
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := rpc.DialOptions(ctx, raw, rpc.WithHTTPClient(client))
	if err != nil {
		return nil, err
	}
	return ethclient.NewClient(r), nil
}
func nodeName(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if h == "127.0.0.1" || h == "::1" {
		return u.Host
	}
	return h
}

// Pin a second endpoint to the first endpoint's actual block hash. A second
// URL is not proof of a different operator. Refuse disagreement, not failover.
func (c *Chain) corroborate(ctx context.Context, b *readSet, nonces map[common.Address]uint64) error {
	if !c.managed {
		return nil
	}
	cc, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	c.mu.Lock()
	primary, index := c.c, c.cur
	c.mu.Unlock()
	if primary == nil || len(c.rpcs) < 2 || index >= len(c.rpcs) {
		return errPeers
	}
	var peer *ethclient.Client
	for _, raw := range c.rpcs {
		if nodeName(raw) == "" || nodeName(raw) == nodeName(c.rpcs[index]) {
			continue
		}
		var x error
		peer, x = openNode(cc, raw)
		if x != nil {
			continue
		}
		defer peer.Close()
		break
	}
	if peer == nil {
		return errPeers
	}
	id, x := peer.ChainID(cc)
	if x != nil || id.Cmp(big.NewInt(chainID)) != 0 {
		return errPeers
	}
	if b.head.checkCanonical(cc, peer) != nil {
		return errPeers
	}
	req := make([]rpc.BatchElem, len(b.items))
	for i, op := range b.items {
		req[i] = rpc.BatchElem{Method: op.Method, Args: op.Args, Result: new(hexutil.Bytes)}
	}
	for i := 0; i < len(req); i += 60 {
		end := min(i+60, len(req))
		if peer.Client().BatchCallContext(cc, req[i:end]) != nil {
			return errPeers
		}
		for j := i; j < end; j++ {
			got := *req[j].Result.(*hexutil.Bytes)
			if req[j].Error != nil || got == nil || !bytes.Equal(got, *b.items[j].Result.(*hexutil.Bytes)) {
				return errPeers
			}
		}
	}
	if len(nonces) > 0 {
		for _, cl := range []*ethclient.Client{primary, peer} {
			var ops []rpc.BatchElem
			var want []uint64
			for a, n := range nonces {
				for _, tag := range []string{"latest", "pending"} {
					ops = append(ops, rpc.BatchElem{Method: "eth_getTransactionCount", Args: []any{a, tag}, Result: new(hexutil.Uint64)})
					want = append(want, n)
				}
			}
			if cl.Client().BatchCallContext(cc, ops) != nil {
				return errPeers
			}
			for i, op := range ops {
				if op.Error != nil || uint64(*op.Result.(*hexutil.Uint64)) != want[i] {
					return errPeers
				}
			}
		}
	}
	if c.client() != primary || b.head.checkCanonical(cc, primary) != nil || b.head.checkCanonical(cc, peer) != nil {
		return errPeers
	}
	return cc.Err()
}
func (s *signingScope) checkPeers(ctx context.Context, from common.Address, tx *types.Transaction) error {
	c := s.e.ch
	if len(c.rpcs) < 2 {
		return errPeers
	}
	if tx == nil || tx.To() == nil || !s.canUse(from) {
		return errScope
	}
	a := *tx.To()
	d := tx.Data()
	var b readSet
	account := b.add("eth_getCode", from)
	nonces := map[common.Address]uint64{from: tx.Nonce()}
	if tx.Type() == types.SetCodeTxType {
		for _, entry := range tx.SetCodeAuthorizations() {
			id, err := entry.Authority()
			if err != nil || !s.selected[id] || entry.Address != (common.Address{}) {
				return errScope
			}
			nonces[id] = entry.Nonce
			b.add("eth_getCode", id)
		}
	}
	var getter, implementation, allowance, balance *hexutil.Bytes
	var grant, fee, credit, reward *hexutil.Bytes
	var spender common.Address
	if len(d) == 4 {
		for _, p := range []struct{ claim, read []byte }{{selClaimArenaRew, selRewardLedger}, {selClaimMining, selBannerLedger}, {selClaimSect, selSectLedger}, {selLineageClaim, selLineageLedger}, {selClaimStipend, selStipendLedger}} {
			if bytes.Equal(d, p.claim) {
				getter = b.word(Arena, p.read)
			}
		}
	}
	if a == FT && len(d) == 68 && bytes.Equal(d[:4], selFTApprove) {
		spender = decAddr(d[4:], 0)
		allowance = b.word(FT, selFTAllowance, wordAddr(from), wordAddr(spender))
	}
	if (a == DAI || a == FT) && len(d) == 68 && bytes.Equal(d[:4], selFTTransfer) {
		id := decAddr(d[4:], 0)
		if !s.canUse(id) {
			return errScope
		}
		balance = b.word(a, selFTBalanceOf, wordAddr(id))
		// The member can wait behind other payments. Check the cash requirement
		// again at the same pinned block as the balance, before paying any FT.
		if from == s.master && a == FT && (s.p.query.Action == "play" || s.p.query.Action == "rotate") {
			ledger := s.e.g.ledger.Reward
			if ledger == (common.Address{}) {
				return errPeers
			}
			reward = b.word(Arena, selRewardLedger)
			grant = b.word(FT, selFTAllowance, wordAddr(id), wordAddr(Arena))
			fee = b.word(Arena, selEntryFee)
			credit = b.word(ledger, selArenaClaimable, wordAddr(id))
		}
	}
	if a == Arena {
		allowance = b.word(FT, selFTAllowance, wordAddr(from), wordAddr(Arena))
	}
	if s.team != (common.Address{}) && (a == s.team || spender == s.team && s.p.strict24()) {
		implementation = b.add("eth_getCode", s.team)
	}
	var code *hexutil.Bytes
	if a != (common.Address{}) {
		code = b.add("eth_getCode", a)
	}
	if b.strictRead(ctx, c, nil) != nil || c.corroborate(ctx, &b, nonces) != nil {
		return errPeers
	}
	if len(*account) != 0 || code != nil && len(*code) == 0 {
		return errPeers
	}
	if tx.Type() == types.SetCodeTxType {
		for _, op := range b.items[1:] {
			if !bytes.Equal(*op.Result.(*hexutil.Bytes), types.AddressToDelegation(s.team)) {
				return errPeers
			}
		}
	}
	if getter != nil && !bytes.Equal(*getter, wordAddr(a)) {
		return errPeers
	}
	if grant != nil && (!bytes.Equal(*reward, wordAddr(s.e.g.ledger.Reward)) || !entryGrantOK(nword(grant), nword(fee), nword(credit))) {
		return errPeers
	}
	if implementation != nil && !matchesTeam(*implementation, s.team, s.master) && !(s.p.query.Action == "drop" && codePinned(parseArtifact(legacyArtifact), *implementation, s.team, s.master)) {
		return errPeers
	}
	if allowance != nil && (a == Arena && nword(allowance).Cmp(entryFee) > 0 || a == FT && decUint(d[4:], 1).Sign() > 0 && nword(allowance).Sign() != 0) {
		return errPeers
	}
	if balance != nil && from == s.master {
		q := s.p.query
		var target *big.Int
		if q.Action == "fund" {
			target = big18(q.FT)
			if a == DAI {
				target = big18(q.Gas)
			}
		} else if q.Action != "transfer" && a == FT {
			target = entryFee
		}
		if target != nil && gap(target, nword(balance)).Cmp(decUint(d[4:], 1)) != 0 {
			return errPeers
		}
	}
	return ctx.Err()
}
