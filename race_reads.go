package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
	"math/big"
	"time"
)

// Narrow path: no genealogy, six reward types or full dashboard refresh before a race.
type readSet struct {
	items []rpc.BatchElem
	head  snapshotBlock
}

func (b *readSet) word(to common.Address, args ...[]byte) *hexutil.Bytes {
	return b.add("eth_call", map[string]any{"to": to, "data": hexutil.Bytes(encode(args...))})
}
func (b *readSet) add(method string, arg any) *hexutil.Bytes {
	result := new(hexutil.Bytes)
	b.items = append(b.items, rpc.BatchElem{Method: method, Args: []any{arg, "latest"}, Result: result})
	return result
}
func nword(p *hexutil.Bytes) *big.Int { return new(big.Int).SetBytes(*p) }
func (b *readSet) read(ctx context.Context, ch *Chain) error {
	for i := 0; i < len(b.items); i += 72 {
		items := b.items[i:min(i+72, len(b.items))]
		if err := ch.retry(ctx, func(c context.Context, cl *ethclient.Client) error { return cl.Client().BatchCallContext(c, items) }); err != nil {
			return err
		}
		for _, a := range items {
			if a.Error != nil || a.Method == "eth_call" && len(*a.Result.(*hexutil.Bytes)) != 32 {
				return errors.New("入场数据缺失，拒绝把未知值当成零")
			}
		}
	}
	return ctx.Err()
}

type racingSeat struct{ queued, games, stamina, ft, credit, allow, enrolled, code *hexutil.Bytes }

func (b *readSet) status(g *Game, a common.Address, day *big.Int) racingSeat {
	return racingSeat{queued: b.word(Arena, selInQueue, wordAddr(a)), games: b.word(g.ledger.Banner, selGamesOnDay, wordAddr(a), wordUint(day))}
}
func (s racingSeat) state() (bool, uint64, error) {
	q, n := nword(s.queued), nword(s.games)
	if q.BitLen() > 1 || !n.IsUint64() || n.Uint64() > 12 {
		return false, 0, errors.New("队列或今日场数异常")
	}
	return q.Sign() != 0, n.Uint64(), nil
}
func (g *Game) entryState(ctx context.Context, a common.Address, day *big.Int) (*PlayerState, error) {
	b := readSet{}
	r := b.status(g, a, day)
	r.stamina = b.word(Arena, selGetStamina, wordAddr(a))
	r.ft = b.word(FT, selFTBalanceOf, wordAddr(a))
	r.credit = b.word(g.ledger.Reward, selArenaClaimable, wordAddr(a))
	r.allow = b.word(FT, selFTAllowance, wordAddr(a), wordAddr(Arena))
	if err := b.read(ctx, g.ch); err != nil {
		return nil, err
	}
	queued, _, err := r.state()
	if err != nil {
		return nil, err
	}
	return &PlayerState{InQueue: queued, GamesToday: nword(r.games), FTBalance: nword(r.ft), ArenaCredit: nword(r.credit), Stamina: nword(r.stamina), FTAllowance: nword(r.allow)}, nil
}
func (g *Game) fastStatus(ctx context.Context, a common.Address, day *big.Int) (bool, uint64, error) {
	b := readSet{}
	r := b.status(g, a, day)
	if err := b.read(ctx, g.ch); err != nil {
		return false, 0, err
	}
	return r.state()
}

type snapshotBlock struct {
	Number hexutil.Uint64 `json:"number"`
	Hash   common.Hash    `json:"hash"`
}

func snapshotAt(ctx context.Context, cl *ethclient.Client, tag string) (snapshotBlock, error) {
	var h snapshotBlock
	if err := cl.Client().CallContext(ctx, &h, "eth_getBlockByNumber", tag, false); err != nil {
		return snapshotBlock{}, fmt.Errorf("读取快照区块失败：%w", err)
	}
	if h.Number == 0 || h.Hash == (common.Hash{}) || tag != "latest" && tag != hexutil.EncodeUint64(uint64(h.Number)) {
		return snapshotBlock{}, errors.New("快照区块缺失或高度不符")
	}
	return h, ctx.Err()
}

func (h snapshotBlock) checkCanonical(ctx context.Context, cl *ethclient.Client) error {
	got, err := snapshotAt(ctx, cl, hexutil.EncodeUint64(uint64(h.Number)))
	if err != nil {
		return err
	}
	if got != h {
		return errors.New("规范区块已变，停止")
	}
	return nil
}

// strictRead binds all chunks to one canonical state, on one connection.
// Never fall back to floating reads if EIP-1898 isn't supported.
func (b *readSet) strictRead(parent context.Context, ch *Chain, settlement *snapshotBlock) error {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	cl := ch.client()
	if cl == nil {
		return errors.New("无法锁定入场节点")
	}
	height, err := cl.BlockNumber(ctx)
	if err != nil || height == 0 || settlement != nil && height < uint64(settlement.Number) {
		return errors.New("快照高度未知或落后，停止")
	}
	head, err := snapshotAt(ctx, cl, hexutil.EncodeUint64(height))
	if err != nil {
		return err
	}
	if settlement != nil {
		if head.Number == settlement.Number && head.Hash != settlement.Hash {
			return errors.New("战绩快照与结算区块不一致")
		}
		if head.Number > settlement.Number {
			if err := settlement.checkCanonical(ctx, cl); err != nil {
				return err
			}
		}
	}
	tag := rpc.BlockNumberOrHashWithHash(head.Hash, true)
	for i := range b.items {
		b.items[i].Args[1] = tag
	}
	for i := 0; i < len(b.items); i += 72 {
		chunk := b.items[i:min(i+72, len(b.items))]
		if err = cl.Client().BatchCallContext(ctx, chunk); err != nil {
			return fmt.Errorf("快照读取失败：%w", err)
		}
		for _, v := range chunk {
			out := *v.Result.(*hexutil.Bytes)
			if v.Error != nil || out == nil || (v.Method == "eth_call" && len(out) != 32) {
				return errors.New("固定区块查询失败或数据缺失，请核实节点支持 EIP-1898")
			}
		}
	}
	if settlement != nil {
		if err := settlement.checkCanonical(ctx, cl); err != nil {
			return err
		}
	}
	// H can still be canonical after a seat was revoked at H+1.
	after, err := snapshotAt(ctx, cl, "latest")
	if err != nil {
		return err
	}
	if head != after || cl != ch.client() {
		return errors.New("节点或快照区块变化，停止")
	}
	b.head = head
	return ctx.Err()
}
