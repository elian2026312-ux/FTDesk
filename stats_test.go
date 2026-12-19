package main

import (
	"context"
	"github.com/ethereum/go-ethereum/common"
	"os"
	"testing"
	"time"
)

func TestStatsRead(t *testing.T) {
	if os.Getenv("FT_PUBLIC_READ") != "1" {
		t.Skip("opt-in")
	}
	e := NewEngine(defaultRPCs, t.TempDir(), &logRing{})
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := e.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	rows := e.loadSeats(ctx, []SeatMeta{{Address: common.Address{}.Hex(), Kind: "member"}}, common.Address{})
	if len(rows) != 1 || rows[0].Err != "" || rows[0].Stamina < 0 || rows[0].Games < 0 || rows[0].Delegation != "" {
		t.Fatal(rows)
	}
	t.Logf("public zero-address: arena=%v lineage=%v sect=%v vest=%v mining=%v banner=%v active=%v stipend=%v", rows[0].Claimable, rows[0].Lineage, rows[0].SectPay, rows[0].Vest, rows[0].Mine, rows[0].Banners, rows[0].Active, rows[0].Stipend)
}
