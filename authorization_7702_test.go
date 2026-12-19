package main

import (
	"context"
	"encoding/json"
	"math/big"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
)

func TestRC3RevokeTwoBatches(t *testing.T) {
	e := freshLocal(t).e
	m, _ := e.master()
	p := deskPlan{query: addrReq{Action: "revoke"}, Master: m.Address.Hex(), Team: common.HexToAddress("0xefa9").Hex(), confirmed: true, day: time.Now().Unix() / 86400}
	var entries []types.SetCodeAuthorization
	for range 25 {
		w := throwaway7702(t)
		p.Addrs = append(p.Addrs, w.Address.Hex())
		auth, err := types.SignSetCode(w.Key, types.SetCodeAuthorization{ChainID: *uint256.NewInt(chainID), Nonce: 1})
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, auth)
	}
	sc := scopeFor(e, p)
	batch := func(n uint64, auth []types.SetCodeAuthorization) error {
		tx := types.NewTx(&types.SetCodeTx{ChainID: uint256.NewInt(chainID), Nonce: n, GasTipCap: uint256.NewInt(1), GasFeeCap: uint256.NewInt(2), Gas: 1000000, Value: uint256.NewInt(0), AuthList: auth})
		return sc.charge(context.Background(), m.Address, tx)
	}
	if err := batch(0, entries[:24]); err != nil {
		t.Fatal(err)
	}
	if batch(1, entries[23:]) == nil || batch(0, entries[24:]) == nil {
		t.Fatal("overlapping signers or reused sponsor nonce allowed")
	}
	if err := batch(1, entries[24:]); err != nil {
		t.Fatal("disjoint second batch denied", err)
	}
	if batch(2, entries[:1]) == nil {
		t.Fatal("signer reused in a third batch")
	}
}

func throwaway7702(t *testing.T) *Wallet {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return &Wallet{Key: key, Address: crypto.PubkeyToAddress(key.PublicKey)}
}

// A sponsor can pay even when one of the authorizations is ignored. Prohibit
// known conflicts before signing, and refuse to trust just a successful receipt.
func TestEIP7702PendingGuard(t *testing.T) {
	for _, mode := range []string{
		"head-advanced", "head-reorg", "head-missing", "current-advanced", "current-missing", "current-reorg", "receipt-reorg-late", "receipt-only-mismatch", "current-only-mismatch",
		"expired", "expired-during-read", "outer-failed", "row-missing", "pending", "pending-revoke", "nonce-changed", "master-pending", "foreign", "already", "partial", "bad-nonce", "changed-after-read", "nonce-missing", "nonce-max", "master-changed", "team-changed", "code-without-nonce", "orphan", "ok", "revoke-ok", "recovery-ok", "recovery-foreign", "recovery-managed", "mixed",
	} {
		t.Run(mode, func(t *testing.T) {
			main := throwaway7702(t)
			team := common.HexToAddress("0xefa9")
			var ws []*Wallet
			for range 24 {
				ws = append(ws, throwaway7702(t))
			}
			last := ws[23].Address
			art := readArtifact()
			code := common.FromHex(art.Code)
			for _, p := range art.Owner {
				copy(code[p:p+32], wordAddr(main.Address))
			}
			for _, p := range art.Implementation {
				copy(code[p:p+32], wordAddr(team))
			}
			var sent, reads, inspected, priced atomic.Int32
			var postCurrent atomic.Int32
			var moved atomic.Bool
			pre, mined, current := common.HexToHash("0xab11"), common.HexToHash("0x9876"), common.HexToHash("0xab13")
			pins := make(map[common.Hash]int)
			pending := 0
			var h common.Hash
			handle := func(x readMsg) any {
				var a common.Address
				if len(x.Params) > 0 {
					_ = json.Unmarshal(x.Params[0], &a)
				}
				var pin struct {
					BlockHash        common.Hash
					RequireCanonical bool
				}
				if x.Method == "eth_getCode" || x.Method == "eth_getTransactionCount" {
					if string(x.Params[1]) == `"pending"` {
						pending++
						if a == last && (mode == "head-advanced" || mode == "head-reorg" && priced.Load() > 0 || sent.Load() > 0 && (mode == "current-advanced" || mode == "current-reorg" || mode == "receipt-reorg-late")) {
							moved.Store(true)
						}
					} else if json.Unmarshal(x.Params[1], &pin) == nil && pin.RequireCanonical {
						pins[pin.BlockHash]++
					}
				}
				switch x.Method {
				case "eth_chainId":
					return hexutil.EncodeUint64(chainID)
				case "eth_getCode":
					if a == last && mode == "expired-during-read" && reads.Load() == 0 {
						time.Sleep(220 * time.Millisecond)
					}
					if a == ws[1].Address && mode == "row-missing" && sent.Load() > 0 {
						return nil
					}
					if a == last && sent.Load() > 0 && pin.RequireCanonical && pin.BlockHash == current {
						postCurrent.Add(1)
						if mode == "current-missing" {
							return nil
						}
					}
					if a == team {
						if strings.HasPrefix(mode, "recovery-") {
							return "0x"
						}
						if mode == "team-changed" && priced.Load() > 0 {
							return "0x"
						}
						return hexutil.Encode(code)
					}
					if a == main.Address {
						return "0x"
					}
					if a == last {
						n := reads.Add(1)
						if mode == "foreign" || mode == "changed-after-read" && n >= 2 {
							return hexutil.Encode(types.AddressToDelegation(common.HexToAddress("0xca77")))
						}
					}
					if mode == "revoke-ok" || strings.HasPrefix(mode, "recovery-") {
						if sent.Load() == 0 {
							return hexutil.Encode(types.AddressToDelegation(team))
						}
						return "0x"
					}
					if mode == "pending-revoke" || mode == "already" || mode == "mixed" && a == last || sent.Load() > 0 && !(mode == "partial" && a == last) {
						return hexutil.Encode(types.AddressToDelegation(team))
					}
					return "0x"
				case "eth_getTransactionCount":
					if a == last && (mode == "receipt-only-mismatch" && pin.BlockHash == mined || mode == "current-only-mismatch" && pin.BlockHash == current) {
						return "0x0"
					}
					if a == last {
						inspected.Add(1)
					}
					if a == last && mode == "bad-nonce" {
						return "0x"
					}
					if a == last && mode == "nonce-missing" {
						return nil
					}
					if a == last && mode == "nonce-max" {
						return "0xffffffffffffffff"
					}
					if a == main.Address && mode == "master-changed" && priced.Load() > 0 {
						return "0x1"
					}
					if a == last && (mode == "code-without-nonce" || mode == "mixed") {
						return "0x0"
					}
					if a == last && mode == "nonce-changed" && reads.Load() >= 2 {
						return "0x1"
					}
					if string(x.Params[1]) == `"pending"` && (a == last && strings.HasPrefix(mode, "pending") || a == main.Address && mode == "master-pending") {
						return "0x1"
					}
					if sent.Load() > 0 && !(mode == "partial" && a == last) {
						return "0x1"
					}
					return "0x0"
				case "eth_gasPrice":
					priced.Add(1)
					return hexutil.EncodeUint64(12e9)
				case "eth_getBalance":
					return hexutil.EncodeBig(big18(50))
				case "eth_sendRawTransaction":
					sent.Add(1)
					var wire hexutil.Bytes
					var tx types.Transaction
					want := 24
					if mode == "mixed" {
						want--
					}
					if json.Unmarshal(x.Params[0], &wire) != nil || tx.UnmarshalBinary(wire) != nil || tx.Type() != types.SetCodeTxType || len(tx.SetCodeAuthorizations()) != want {
						t.Error("expected one correctly scoped type-4 batch")
					}
					outer, err := types.Sender(types.NewPragueSigner(big.NewInt(chainID)), &tx)
					if err != nil || outer != main.Address || tx.To() == nil || *tx.To() != (common.Address{}) || tx.Value().Sign() != 0 || len(tx.Data()) != 0 {
						t.Error("wrong sponsor or destination")
					}
					for i, auth := range tx.SetCodeAuthorizations() {
						who, x := auth.Authority()
						dst := team
						if (mode == "revoke-ok" || strings.HasPrefix(mode, "recovery-")) || mode == "pending-revoke" {
							dst = common.Address{}
						}
						if x != nil || i >= len(ws) || who != ws[i].Address || auth.Address != dst || auth.ChainID.ToBig().Cmp(big.NewInt(chainID)) != 0 {
							t.Error("wrong authority, target or scope")
						}
					}
					h = tx.Hash()
					return h
				case "eth_blockNumber":
					if sent.Load() > 0 {
						return "0xd"
					}
					return "0xb"
				case "eth_getBlockByNumber":
					if string(x.Params[0]) == `"0xb"` {
						return snapshotBlock{Number: 11, Hash: pre}
					}
					if string(x.Params[0]) == `"0xd"` {
						return snapshotBlock{Number: 13, Hash: current}
					}
					if string(x.Params[0]) == `"latest"` {
						n, bh := "0xb", pre
						if sent.Load() > 0 {
							n, bh = "0xd", current
						}
						if mode == "head-missing" {
							return nil
						}
						if moved.Load() && mode != "receipt-reorg-late" {
							bh = common.HexToHash("0xab14")
							if strings.HasSuffix(mode, "-advanced") {
								n = "0xe"
							}
						}
						return map[string]any{"number": n, "hash": bh}
					}
					if string(x.Params[0]) != `"0xc"` {
						t.Error("not the receipt height")
					}
					bh := mined
					if mode == "orphan" || mode == "receipt-reorg-late" && moved.Load() {
						bh = common.HexToHash("0x9988")
					}
					return map[string]any{"number": "0xc", "hash": bh}
				case "eth_getTransactionReceipt":
					status := uint64(1)
					if mode == "outer-failed" {
						status = 0
					}
					return &types.Receipt{Type: types.SetCodeTxType, TxHash: h, BlockHash: common.HexToHash("0x9876"), BlockNumber: big.NewInt(12), Status: status, Logs: []*types.Log{}}
				default:
					t.Errorf("unexpected RPC: %s", x.Method)
					return nil
				}
			}
			srv := testRPC(t, handle)
			defer srv.Close()
			e := NewEngine([]string{srv.URL}, t.TempDir(), &logRing{})
			e.ready = true
			e.team = team.Hex()
			kind := "delegate"
			if mode == "pending-revoke" || (mode == "revoke-ok" || strings.HasPrefix(mode, "recovery-")) {
				kind = "revoke"
			}
			p := deskPlan{query: addrReq{Action: kind}, Master: main.Address.Hex(), Team: team.Hex(), Total: len(ws), day: time.Now().Unix() / 86400}
			if strings.HasPrefix(mode, "recovery-") {
				e.team = ""
				p.query.Action = "revoke"
				p.confirmed = true
				p.query.Recovery = team.Hex()
				if mode == "recovery-foreign" {
					p.Team = common.HexToAddress("0x1111").Hex()
					p.query.Recovery = p.Team
				}
			}
			for _, w := range ws {
				p.Addrs = append(p.Addrs, w.Address.Hex())
			}
			j := &Job{}
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			if mode == "expired" {
				p.expires = time.Now().Add(-time.Second)
			}
			if mode == "expired-during-read" {
				p.expires = time.Now().Add(150 * time.Millisecond)
			}
			if mode == "recovery-managed" {
				peer := testRPC(t, func(x readMsg) any {
					if x.Method == "eth_sendRawTransaction" {
						t.Error("sent to witness")
						return nil
					}
					return handle(x)
				})
				defer peer.Close()
				e.ch.rpcs = append(e.ch.rpcs, peer.URL)
				e.ch.managed = true
				keys := []string{hexutil.Encode(crypto.FromECDSA(main.Key))}
				for _, w := range ws {
					keys = append(keys, hexutil.Encode(crypto.FromECDSA(w.Key)))
				}
				if err := e.v.Create(t.Name(), "", 0, keys, "test"); err != nil {
					t.Fatal(err)
				}
				ctx = context.WithValue(ctx, scopeKey{}, scopeFor(e, p))
			}
			err := e.teamWork(ctx, j, p, ws, main)
			srv.Close()
			switch mode {
			case "head-advanced", "head-reorg", "head-missing":
				if err == nil || sent.Load() != 0 || j.Done != 0 || mode != "head-missing" && !moved.Load() || mode != "head-reorg" && priced.Load() != 0 {
					t.Errorf("unstable snapshot: moved=%v sent=%d done=%d err=%v", moved.Load(), sent.Load(), j.Done, err)
				}
			case "already":
				if err != nil || sent.Load() != 0 || j.Done != 24 {
					t.Errorf("already: %v sends=%d done=%d", err, sent.Load(), j.Done)
				}
			case "recovery-managed":
				if err != nil || sent.Load() != 1 || j.Done != 24 || pins[current] < 51 || pins[mined] < 51 {
					t.Fatalf("detached managed recovery err=%v sends=%d done=%d", err, sent.Load(), j.Done)
				}
			case "ok", "revoke-ok", "recovery-ok", "mixed":
				// Each snapshot: team code plus code and confirmed nonce for all 25 accounts.
				if pins[pre] != 2*51 || pins[mined] != 51 || pins[current] != 51 || pending != 3*25+1 || postCurrent.Load() != 1 {
					t.Errorf("unbound state: before=%d receipt=%d current=%d pending=%d", pins[pre], pins[mined], pins[current], pending)
				}
				if err != nil || sent.Load() != 1 || j.Done != 24 {
					t.Errorf("valid path: %v sends=%d done=%d", err, sent.Load(), j.Done)
				}
			case "expired", "expired-during-read":
				if err == nil || sent.Load() != 0 || priced.Load() != 0 || mode == "expired-during-read" && reads.Load() == 0 {
					t.Errorf("expired before tuple signing: sent=%d priced=%d reads=%d err=%v", sent.Load(), priced.Load(), reads.Load(), err)
				}
			case "partial", "code-without-nonce", "orphan", "outer-failed", "row-missing", "current-advanced", "current-missing", "current-reorg", "receipt-reorg-late", "receipt-only-mismatch", "current-only-mismatch":
				if (mode == "current-advanced" || mode == "current-reorg" || mode == "receipt-reorg-late") && !moved.Load() {
					t.Error("did not reach final pending check")
				}
				if err == nil || !strings.Contains(err.Error(), "回执块") || !strings.Contains(err.Error(), "当前") || !strings.Contains(err.Error(), "勿重发") {
					t.Errorf("missing both summaries: %v", err)
				}
				if mode == "row-missing" && (err == nil || !strings.Contains(err.Error(), "匹配23") || !strings.Contains(err.Error(), "未知1")) {
					t.Error("lost unaffected seats", err)
				}
				if postCurrent.Load() == 0 {
					t.Error("receipt verification stopped before latest state read for last account")
				}
				if err == nil || sent.Load() != 1 || j.Done != 0 {
					t.Errorf("no silent success: %v sends=%d done=%d", err, sent.Load(), j.Done)
				}
			default:
				if err == nil || sent.Load() != 0 || j.Done != 0 {
					t.Errorf("%s: must block before broadcast: sends=%d done=%d err=%v", mode, sent.Load(), j.Done, err)
				}
			}
			if (mode == "pending" || mode == "pending-revoke") && inspected.Load() < 2 {
				t.Error("must compare the confirmed and pending nonce")
			}
		})
	}
}
