package main

import (
	"context"
	"math/big"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Isolate log.Fatal, the browser and the wallet. An occupied port must not silently open a second dashboard.
func TestNoSecondServerOnOccupiedPort(t *testing.T) {
	if os.Getenv("FT_TEST_RESERVED_ADDR") != "" && os.Getenv("FT_TEST_RESERVED_ROOT") != "" {
		runWeb([]string{"http://127.0.0.1:1"}, os.Getenv("FT_TEST_RESERVED_ADDR"), os.Getenv("FT_TEST_RESERVED_ROOT"), true)
		return
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	root := t.TempDir()
	c, cancel := context.WithTimeout(context.Background(), 2400*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(c, os.Args[0], "-test.run=^TestNoSecondServerOnOccupiedPort$")
	cmd.Env = append(os.Environ(), "FT_TEST_RESERVED_ADDR="+l.Addr().String(), "FT_TEST_RESERVED_ROOT="+root)
	out, err := cmd.CombinedOutput()
	if strings.Contains(string(out), "?t=") || c.Err() != nil || err == nil || !strings.Contains(string(out), "端口被占用") {
		t.Fatal("another server was started, or the occupied port was not rejected")
	}
}
func TestSingleRoundRejectsJumps(t *testing.T) {
	claims, done, joins := 0, 0, 0
	a := auto24{interval: time.Millisecond, timeout: 100 * time.Millisecond, read: func(context.Context) (*PlayerState, error) {
		return &PlayerState{Stamina: big.NewInt(2), GamesToday: big.NewInt(4)}, nil
	}, enter: func(*PlayerState) bool { joins++; return true }, check: func(context.Context) (bool, uint64, error) { return false, 6, nil }, progress: func(n int) { done = n }, claim: func() bool { claims++; return true }}
	err := a.play(context.Background(), 1)
	if err == nil || !strings.Contains(err.Error(), "战绩跳变") || joins != 1 || done != 0 || claims != 0 {
		t.Fatalf("unexpected counter accepted: joins=%d progress=%d claims=%d, err=%v", joins, done, claims, err)
	}
}
