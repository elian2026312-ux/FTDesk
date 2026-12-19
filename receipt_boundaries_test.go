package main

import (
	"context"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

func TestReceiptEventOrderBoundaries(t *testing.T) {
	id := common.HexToHash("0x35")
	a := types.Log{Address: Arena, Topics: []common.Hash{gameOpened, id}, BlockNumber: 101, BlockHash: common.HexToHash("0x5511"), TxHash: common.HexToHash("0x7733"), TxIndex: 3, Index: 7}
	r := &types.Receipt{TransactionIndex: a.TxIndex, Logs: []*types.Log{&a}}
	c := a
	c.Topics = []common.Hash{gameClosed, id}
	c.Index++
	if ordered(r, c) {
		t.Fatal("accepted same-transaction close absent from receipt")
	}
	copyClose := c
	r.Logs = append(r.Logs, &copyClose)
	if !ordered(r, c) {
		t.Fatal("missing positive control for same-transaction settlement")
	}
	copyClose.Removed = true
	if ordered(r, c) {
		t.Fatal("removed log still proves close")
	}
	c.TxHash = common.HexToHash("0x7734")
	for _, pair := range []struct {
		tx, index uint
		want      bool
	}{{4, 8, true}, {4, 6, false}, {2, 8, false}, {4, 7, false}, {3, 8, false}} {
		c.TxIndex, c.Index = pair.tx, pair.index
		if ordered(r, c) != pair.want {
			t.Errorf("invalid event order verdict for tx=%d log=%d", pair.tx, pair.index)
		}
	}
}

func TestAuthorizationClockEdges(t *testing.T) {
	end := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	day := end.Add(-time.Hour).Unix() / 86400
	for _, expiry := range []time.Time{end.Add(-time.Second), end.Add(time.Minute)} {
		b := prepared7702{plan: deskPlan{day: day, expires: expiry}}
		limit := end
		if expiry.Before(limit) {
			limit = expiry
		}
		ctx, cancel := context.WithCancel(context.Background())
		if b.validAt(ctx, limit.Add(-time.Nanosecond)) != nil || b.validAt(ctx, limit) == nil || b.validAt(ctx, limit.Add(time.Second)) == nil {
			cancel()
			t.Fatal("authorization clock failed at the earlier of midnight and ticket expiry")
		}
		cancel()
		if b.validAt(ctx, limit.Add(-time.Second)) == nil {
			t.Fatal("cancelled authorization scope was accepted")
		}
	}
}
