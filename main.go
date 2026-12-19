package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var defaultRPCs = []string{
	"https://rpc.anubispace.org",
	"https://rpc1.anubispace.org",
	"https://rpc2.anubispace.org",
	"https://rpc3.anubispace.org",
	"https://rpc.ailgns.dev",
}

func main() {
	here := filepath.Dir(mustExecutable())
	walletsPath := flag.String("wallets", filepath.Join(here, "wallets.txt"), "私钥文件，每行一个")
	rpcFlag := flag.String("rpc", "", "RPC 地址，逗号分隔；默认 Anubis 官方 5 个")
	interval := flag.Int("interval", 20, "主循环间隔（秒）")
	claimsEvery := flag.Int("claims-every", 1, "每 N 轮跑一次领奖（1=每轮都查）")
	once := flag.Bool("once", false, "只跑一轮就退出")
	dryRun := flag.Bool("dry-run", false, "只查询不发交易")
	bindMode := flag.Bool("bind", false, "执行拜师绑定（小号拜 -master，主号拜 GENESIS）")
	masterPath := flag.String("master", "", "主号私钥文件（单行）")
	importMode := flag.Bool("import", false, "终端隐藏输入导入助记词/私钥（创建或补充密钥库）")
	cliMode := flag.Bool("cli", false, "命令行模式（默认启动网页版）")
	webAddr := flag.String("addr", "127.0.0.1:8899", "网页版监听地址（仅本机）")
	dataDir := flag.String("data", "", "数据目录，默认程序同级 .data")
	noOpen := flag.Bool("no-open", false, "不自动打开浏览器")
	fundMode := flag.Bool("fund-ft", false, "主号给小号转 FT")
	ftAmount := flag.Int64("ft-amount", 90, "单号钱包补足目标，1–90 FT；只转差额")
	flag.Parse()

	rpcs := defaultRPCs
	if *rpcFlag != "" {
		rpcs = strings.Split(*rpcFlag, ",")
		for i := range rpcs {
			rpcs[i] = strings.TrimSpace(rpcs[i])
		}
	}

	if *importMode {
		if err := runImport(*dataDir); err != nil {
			fmt.Fprintln(os.Stderr, "  ✗", err)
			os.Exit(1)
		}
		return
	}
	if !*cliMode && !*bindMode && !*fundMode {
		runWeb(rpcs, *webAddr, *dataDir, *noOpen)
		return
	}

	wallets, err := LoadWallets(*walletsPath)
	if err != nil {
		log.Fatalf("加载钱包失败: %v", err)
	}
	log.Printf("加载 %d 个钱包", len(wallets))
	for _, w := range wallets {
		log.Printf("  %s", w.Address.Hex())
	}

	ch := NewChain(rpcs, chainID)
	game := NewGame(ch)

	ctx := context.Background()
	if err := ch.Dial(ctx); err != nil {
		log.Fatalf("连接 Anubis 主网失败: %v", err)
	}
	if err := game.Resolve(ctx); err != nil {
		log.Fatalf("解析合约失败: %v", err)
	}
	log.Printf("合约就绪: arena=%s ft=%s", Arena.Hex()[:10], FT.Hex()[:10])
	log.Printf("  reward=%s banner=%s stipend=%s lineage=%s sect=%s",
		game.ledger.Reward.Hex()[:10], game.ledger.Banner.Hex()[:10],
		game.ledger.Stipend.Hex()[:10], game.ledger.Lineage.Hex()[:10],
		game.ledger.Sect.Hex()[:10])
	if *bindMode || *fundMode {
		if *masterPath == "" {
			log.Fatal("需要 -master 指定主号私钥文件")
		}
		mw, err := LoadWallets(*masterPath)
		if err != nil || len(mw) == 0 {
			log.Fatalf("加载主号失败: %v", err)
		}
		if *fundMode {
			runFundFT(ctx, game, wallets, mw[0], *ftAmount, *dryRun)
		} else {
			runBind(ctx, game, wallets, mw[0], *dryRun)
		}
		return
	}
	if gid, err := game.CurrentGameID(ctx); err == nil {
		if wc, err := game.WaitingCount(ctx); err == nil {
			log.Printf("当前 gameId=%s 等待席位=%s", gid, wc)
		}
	}
	if fee, err := game.EntryFee(ctx); err == nil {
		log.Printf("报名费 %.0f FT/场，体力日重置 08:00 UTC+8", fdiv(fee, 1e18))
	}

	cycle := 0
	for {
		cycle++
		cycleCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
		fee := entryFee
		if f, err := game.EntryFee(cycleCtx); err == nil && f != nil {
			fee = f
		}

		entered := 0
		for _, w := range wallets {
			st, err := game.PlayerState(cycleCtx, w.Address)
			if err != nil {
				log.Printf("%s 状态查询失败: %v", short(w.Address), err)
				continue
			}
			if game.tryEnter(cycleCtx, w, st, fee, *dryRun) {
				entered++
			}
		}

		if cycle%*claimsEvery == 0 || cycle == 1 {
			for _, w := range wallets {
				game.tryClaims(cycleCtx, w, *dryRun)
			}
		}

		if cycle%20 == 0 {
			log.Printf("cycle=%d 本轮新进场=%d", cycle, entered)
		}

		cancel()
		if *once {
			return
		}
		time.Sleep(time.Duration(*interval) * time.Second)
	}
}

func mustExecutable() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return exe
}
