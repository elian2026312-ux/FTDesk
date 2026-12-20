package main

import (
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
)

var defaultRPCs = []string{
	"https://rpc.anubispace.org",
	"https://rpc1.anubispace.org",
	"https://rpc2.anubispace.org",
	"https://rpc3.anubispace.org",
	"https://rpc.ailgns.dev",
}

func main() {
	rpc := flag.String("rpc", "", "HTTPS 节点，可用逗号分隔；本机测试可用回环 HTTP")
	addr := flag.String("addr", "127.0.0.1:8899", "仅监听本机；未指定时遇占用换空闲端口，指定后固定")
	data := flag.String("data", "", "独立数据目录")
	noOpen := flag.Bool("no-open", false, "仅向终端显示一次性本机入口，勿转发")
	live := flag.Bool("live", false, "明确启用实付；仍须解锁、预览并再次输入密码")
	dry := flag.Bool("dry-run", false, "只读，不解锁、不签名、不广播（默认）")
	offline := flag.Bool("offline", false, "离线只读，不连接节点")
	imp := flag.Bool("import", false, "只从本机隐藏终端导入，不开网页")
	flag.Parse()
	fail := func(s string) { fmt.Fprintln(os.Stderr, s); os.Exit(2) }
	if flag.NArg() != 0 || *imp && (*dry || *offline || *live) || *live && (*dry || *offline) {
		fail("模式冲突或存在多余参数，未启动")
	}
	if *imp {
		if err := runImport(*data); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	rpcs := defaultRPCs
	if *rpc != "" {
		rpcs = strings.Split(*rpc, ",")
		for i, s := range rpcs {
			u, err := url.Parse(strings.TrimSpace(s))
			if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !(u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")) {
				fail("节点须使用 HTTPS 或回环 HTTP，不接受内嵌凭据或查询参数")
			}
			rpcs[i] = u.String()
		}
	}
	if *offline {
		rpcs = nil
	}
	auto := true
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "addr" {
			auto = false
		}
	})
	serveDesk(rpcs, *addr, *data, *noOpen, *live, auto)
}
