package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
)

// Chain 是带 RPC 故障转移的只读+写客户端，结构与 funbot 的 chain.go 一致：
// 多个 RPC 轮询、eth_call 批量、legacy 交易发送、receipt 等待。
type Chain struct {
	readOnly bool
	managed  bool
	mu       sync.Mutex
	dialMu   sync.Mutex
	sendMu   sync.Mutex
	rpcs     []string
	cur      int
	c        *ethclient.Client
	chainID  int64
	gasPrice *big.Int
}

const (
	defaultGasPrice = 60_000_000_000 // Anubis 主网 gasPrice 实测 12~60 Gwei 浮动
	txWait          = 3 * time.Minute
)

func NewChain(rpcs []string, chainID int64) *Chain {
	return &Chain{rpcs: rpcs, chainID: chainID, gasPrice: big.NewInt(defaultGasPrice)}
}

func (c *Chain) Dial(ctx context.Context) error {
	if len(c.rpcs) == 0 {
		return errors.New("未配置 RPC")
	}
	c.dialMu.Lock()
	defer c.dialMu.Unlock()
	if c.client() != nil {
		return nil
	}
	c.mu.Lock()
	start := c.cur
	c.mu.Unlock()
	var last error
	for offset := range c.rpcs {
		i := (start + offset) % len(c.rpcs)
		attemptCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		cl, err := openNode(attemptCtx, c.rpcs[i])
		if err != nil {
			cancel()
			last = err
			continue
		}
		id, err := cl.ChainID(attemptCtx)
		cancel()
		if err != nil {
			cl.Close()
			last = err
			continue
		}
		if id.Cmp(big.NewInt(c.chainID)) != 0 {
			cl.Close()
			last = fmt.Errorf("%s chainId=%s 应为 %d", c.rpcs[i], id, c.chainID)
			continue
		}
		c.mu.Lock()
		c.c, c.cur = cl, i
		c.mu.Unlock()
		return nil
	}
	return fmt.Errorf("所有 RPC 都连不上: %w", last)
}

func (c *Chain) client() *ethclient.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.c
}

func (c *Chain) GasPrice() *big.Int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return new(big.Int).Set(c.gasPrice)
}

func (c *Chain) refreshGasPrice(ctx context.Context) {
	_, _ = c.livePrice(ctx)
}

// Never price a signature from the fallback or an earlier failed quote. No lock across network I/O.
func (c *Chain) livePrice(ctx context.Context) (*big.Int, error) {
	var price *big.Int
	err := c.retry(ctx, func(cc context.Context, cl *ethclient.Client) error {
		gp, err := cl.SuggestGasPrice(cc)
		price = gp
		return err
	})
	if err != nil || price == nil || price.Sign() <= 0 || price.Cmp(big.NewInt(120_000_000_000)) > 0 {
		return nil, errors.New("Gas 报价缺失或超过 120 Gwei，未签名")
	}
	c.mu.Lock()
	c.gasPrice = new(big.Int).Set(price)
	c.mu.Unlock()
	return price, nil
}

// retry 对一次链上操作做故障转移重试；节点挂了自动切下一个。
func (c *Chain) retry(ctx context.Context, fn func(context.Context, *ethclient.Client) error) error {
	if len(c.rpcs) == 0 {
		return errors.New("未配置 RPC")
	}
	var last error
	for attempt := 0; attempt < len(c.rpcs)*2; attempt++ {
		cl := c.client()
		if cl == nil {
			if err := c.Dial(ctx); err != nil {
				return err
			}
			cl = c.client()
			if cl == nil {
				last = errors.New("RPC 已切换")
				continue
			}
		}
		attemptCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := fn(attemptCtx, cl)
		cancel()
		if err == nil {
			return nil
		}
		last = err
		if errors.Is(err, ethereum.NotFound) || strings.Contains(err.Error(), "execution reverted") {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.mu.Lock()
		if c.c == cl {
			c.c.Close()
			c.c = nil
			c.cur = (c.cur + 1) % len(c.rpcs)
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	return last
}

func (c *Chain) Call(ctx context.Context, to common.Address, data []byte) ([]byte, error) {
	return c.CallFrom(ctx, common.Address{}, to, data)
}

// CallFrom 带 from 的 eth_call，用于交易前模拟（不落链）。
func (c *Chain) CallFrom(ctx context.Context, from, to common.Address, data []byte) ([]byte, error) {
	var out []byte
	msg := ethereum.CallMsg{To: &to, Data: data}
	if from != (common.Address{}) {
		msg.From = from
	}
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		v, err := cl.CallContract(ctx, msg, nil)
		out = v
		return err
	})
	return out, err
}

// CallBatch 批量 eth_call（每批最多 80 条），返回值与错误一一对应。
func (c *Chain) CallBatch(ctx context.Context, to common.Address, datas [][]byte) ([][]byte, []error) {
	out := make([][]byte, len(datas))
	errs := make([]error, len(datas))
	for start := 0; start < len(datas); start += 80 {
		end := min(start+80, len(datas))
		values, failures := c.callBatchChunk(ctx, to, datas[start:end])
		copy(out[start:end], values)
		copy(errs[start:end], failures)
	}
	return out, errs
}

func (c *Chain) callBatchChunk(ctx context.Context, to common.Address, datas [][]byte) ([][]byte, []error) {
	out := make([][]byte, len(datas))
	errs := make([]error, len(datas))
	if len(datas) == 0 {
		return out, errs
	}
	reqs := make([]rpc.BatchElem, len(datas))
	results := make([]hexutil.Bytes, len(datas))
	for i, d := range datas {
		reqs[i] = rpc.BatchElem{
			Method: "eth_call",
			Args:   []any{map[string]any{"to": to, "data": hexutil.Bytes(d)}, "latest"},
			Result: &results[i],
		}
	}
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		return cl.Client().BatchCallContext(ctx, reqs)
	})
	if err != nil {
		for i := range errs {
			errs[i] = err
		}
		return out, errs
	}
	for i := range reqs {
		if reqs[i].Error != nil {
			errs[i] = reqs[i].Error
			continue
		}
		out[i] = results[i]
	}
	return out, errs
}

func (c *Chain) BlockNumber(ctx context.Context) (uint64, error) {
	var n uint64
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		v, err := cl.BlockNumber(ctx)
		n = v
		return err
	})
	return n, err
}

func (c *Chain) PendingNonce(ctx context.Context, a common.Address) (uint64, error) {
	var n uint64
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		v, err := cl.PendingNonceAt(ctx, a)
		n = v
		return err
	})
	return n, err
}

func (c *Chain) BalanceAt(ctx context.Context, a common.Address) (*big.Int, error) {
	var bal *big.Int
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		v, err := cl.BalanceAt(ctx, a, nil)
		bal = v
		return err
	})
	return bal, err
}

// EstimateGas 预估 Gas；失败时返回零，调用方不得签名。
func (c *Chain) EstimateGas(ctx context.Context, from common.Address, to common.Address, data []byte, _ uint64) uint64 {
	var gas uint64
	err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
		// Omit price while estimating: zero-DAI children may need a top-up before signing.
		v, err := cl.EstimateGas(ctx, ethereum.CallMsg{
			From: from, To: &to, Data: data,
		})
		gas = v
		return err
	})
	if err != nil || gas == 0 || gas > 12000000 {
		return 0
	}
	return gas + gas/4 + 20_000
}

// Send makes one RPC attempt. An ambiguous response is not consent to resubmit.
func (c *Chain) Send(ctx context.Context, tx *types.Transaction) error {
	if c.readOnly {
		return errors.New("只读模式禁止广播")
	}
	if _, err := c.scope(ctx); err != nil {
		return err
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.Dial(ctx); err != nil {
		return err
	}
	cl := c.client()
	if cl == nil {
		return errors.New("RPC 已切换")
	}
	s, x := c.scope(ctx)
	if x != nil {
		return x
	}
	if c.managed {
		if x = s.consume(tx); x != nil {
			return x
		}
	}
	payload, err := tx.MarshalBinary()
	if err != nil {
		return err
	}
	var got common.Hash
	attempt, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := attempt.Err(); err != nil {
		return err
	}
	if cut, ok := attempt.Deadline(); ok && !time.Now().Before(cut) {
		return context.DeadlineExceeded
	}
	err = cl.Client().CallContext(attempt, &got, "eth_sendRawTransaction", hexutil.Encode(payload))
	if err != nil {
		return err
	}
	if got != tx.Hash() {
		return errors.New("节点返回不同交易哈希，停止不重发")
	}
	return nil
}

func (c *Chain) WaitReceipt(ctx context.Context, h common.Hash) (*types.Receipt, error) {
	ctx, cancel := context.WithTimeout(ctx, txWait)
	defer cancel()
	delay := 350 * time.Millisecond
	for {
		var rec *types.Receipt
		err := c.retry(ctx, func(ctx context.Context, cl *ethclient.Client) error {
			v, err := cl.TransactionReceipt(ctx, h)
			rec = v
			return err
		})
		if err == nil && rec != nil {
			return rec, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
			delay = min(delay+150*time.Millisecond, 1500*time.Millisecond)
		}
	}
}
