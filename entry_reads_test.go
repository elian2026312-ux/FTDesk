package main

import (
	"context"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"math/big"
	"os"
	"sort"
	"sync/atomic"
	"testing"
	"time"
)

func TestRaceReadScope(t *testing.T) {
	var calls atomic.Int32
	srv := testRPC(t, func(x readMsg) any {
		switch x.Method {
		case "eth_chainId":
			return hexutil.EncodeUint64(chainID)
		case "eth_call":
			calls.Add(1)
			_, d := callParts(x)
			n := uint64(0)
			switch string(d[:4]) {
			case string(selGetStamina):
				n = 8
			case string(selGamesOnDay):
				n = 4
			case string(selArenaClaimable):
				n = 5
			case string(selFTAllowance):
				n = 6
			case string(selFTBalanceOf):
				n = 7
			}
			return hexutil.Encode(wordUint64(n))
		}
		t.Errorf("requires only read actions, got %s", x.Method)
		return nil
	})
	defer srv.Close()
	g := NewGame(NewChain([]string{srv.URL}, chainID))
	g.day0 = big.NewInt(2)
	day := g.GameDay()
	a := common.HexToAddress("0x2266")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	old, err := g.PlayerState(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	n := calls.Load()
	now, err := g.entryState(ctx, a, day)
	if err != nil {
		t.Fatal(err)
	}
	srv.Close()
	count := calls.Load()
	if old.InQueue != now.InQueue || old.GamesToday.Cmp(now.GamesToday) != 0 || old.Stamina.Cmp(now.Stamina) != 0 || old.ArenaCredit.Cmp(now.ArenaCredit) != 0 || old.FTBalance.Cmp(now.FTBalance) != 0 || old.FTAllowance.Cmp(now.FTAllowance) != 0 {
		t.Fatal("entry fields no longer match full observation")
	}
	if count-n > 6 || count-n >= n {
		t.Fatal("redundant reads", n, count-n)
	}
	t.Logf("same six decisions, full path %d vs race path %d contract reads", n, count-n)
}

// Opt in separately. Both paths use the same warmed RPC and a non-user address.
// Only compare preparation reads. Never treat this as paid match time or fee savings.
func TestTimedPublicRaceReads(t *testing.T) {
	if os.Getenv("FT_TIME_READS") != "1" {
		t.Skip("opt-in")
	}
	ctx, stop := context.WithTimeout(context.Background(), 65*time.Second)
	defer stop()
	ch := NewChain(defaultRPCs[:1], chainID)
	g := NewGame(ch)
	if err := g.Resolve(ctx); err != nil {
		t.Fatal(err)
	}
	a := common.Address{}
	day := g.GameDay()
	var full, rapid []int64
	for i := 0; i < 6; i++ {
		var view *PlayerState
		var err error
		start := time.Now()
		if (i+i/2)%2 == 0 {
			view, err = g.PlayerState(ctx, a)
			full = append(full, time.Since(start).Milliseconds())
		} else {
			view, err = g.entryState(ctx, a, day)
			rapid = append(rapid, time.Since(start).Milliseconds())
		}
		if err != nil || view == nil || view.Stamina == nil || view.GamesToday == nil || view.FTBalance == nil || view.ArenaCredit == nil || view.FTAllowance == nil {
			t.Fatal("read failed", err)
		}
	}
	sort.Slice(full, func(i, j int) bool { return full[i] < full[j] })
	sort.Slice(rapid, func(i, j int) bool { return rapid[i] < rapid[j] })
	t.Logf("非用户零地址 · 报名前读取各三次（毫秒）全量 %v，批量必要字段 %v；中位数 %d → %d 毫秒。非整局用时。", full, rapid, full[1], rapid[1])
}
