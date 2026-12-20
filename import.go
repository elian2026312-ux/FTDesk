package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/term"
)

var stdin = bufio.NewReader(os.Stdin)

func readHidden() (string, error) {
	if !term.IsTerminal(int(syscall.Stdin)) {
		return "", fmt.Errorf("需要交互式终端才能隐藏输入，已停止；请在终端里直接运行")
	}
	b, err := term.ReadPassword(int(syscall.Stdin))
	fmt.Println()
	defer func() {
		for i := range b {
			b[i] = 0
		}
	}()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func readLine(prompt, def string) string {
	fmt.Print(prompt)
	s, _ := stdin.ReadString('\n')
	if s = strings.TrimSpace(s); s == "" {
		return def
	}
	return s
}

func askPassword(isNew bool) (string, error) {
	if !isNew {
		fmt.Print("  密钥库密码: ")
		return readHidden()
	}
	fmt.Print("  给密钥库设一个密码（至少 12 个字符）: ")
	pw, err := readHidden()
	if err != nil {
		return "", err
	}
	fmt.Print("  再输一次: ")
	again, err := readHidden()
	if err != nil {
		return "", err
	}
	if pw != again {
		return "", fmt.Errorf("两次输入不一致")
	}
	return pw, nil
}

func secretSummary(s string) string {
	f := strings.Fields(s)
	if len(f) == 1 {
		return fmt.Sprintf("已输入私钥：%d 位（内容不显示）", len(strings.TrimPrefix(f[0], "0x")))
	}
	return fmt.Sprintf("已输入助记词：%d 个单词（内容不显示）", len(f))
}

// runImport 终端交互导入：密码、助记词、私钥全部隐藏输入，屏幕只显示单词数和派生出的地址。
func runImport(dataDir string) error {
	g, err := lockGroup(dataDir)
	if err != nil {
		return err
	}
	defer g.close()
	v := NewVault(filepath.Join(g.dir, "keys.json"))
	if err = v.joinGroup(g); err != nil {
		return err
	}
	fmt.Printf("\n  凌烟阁决 · 导入账号 → %q\n", v.path)
	fmt.Println("  助记词/私钥全程隐藏输入，不会显示，也不会写入明文文件。")

	if v.Exists() {
		pw, err := askPassword(false)
		if err != nil {
			return err
		}
		if err := v.Unlock(pw); err != nil {
			return err
		}
		fmt.Printf("  ✓ 已解锁，当前 %d 个账号\n", len(v.Meta()))
		fmt.Println("  已有密钥库：可继续导入私钥，或从已保存的助记词接着派生。")
		if v.HasMnemonic() && strings.HasPrefix(strings.ToLower(readLine("  继续派生更多账号？(y/N): ", "n")), "y") {
			n, _ := strconv.Atoi(readLine("  再派生几个（默认 5）: ", "5"))
			if err := v.Derive(n, readLine("  名称前缀（默认 凌烟阁）: ", "凌烟阁")); err != nil {
				return err
			}
			fmt.Printf("  ✓ 现在共 %d 个账号\n", len(v.Meta()))
		}
		for {
			fmt.Print("\n  私钥（直接回车结束）: ")
			k, err := readHidden()
			if err != nil {
				return err
			}
			if k == "" {
				break
			}
			fmt.Println("  " + secretSummary(k))
			if err := v.ImportKey(k, readLine("  备注: ", "")); err != nil {
				fmt.Printf("  ✗ %v\n", err)
				continue
			}
			fmt.Println("  ✓ 已加入")
		}
		return printSeats(v)
	}

	fmt.Print("\n  助记词（空格分隔，直接回车=改为只导入私钥）: ")
	mn, err := readHidden()
	if err != nil {
		return err
	}
	var keys []string
	count, label := 0, readLine("  名称前缀（默认 凌烟阁）: ", "凌烟阁")
	if mn != "" {
		fmt.Println("  " + secretSummary(mn))
		addr, err := PreviewMnemonic(mn)
		if err != nil {
			return err
		}
		fmt.Printf("  → 第 0 个地址（主号）%s\n", addr)
		if !strings.HasPrefix(strings.ToLower(readLine("  对吗？(y/n): ", "n")), "y") {
			return fmt.Errorf("已取消")
		}
		count, _ = strconv.Atoi(readLine("  派生几个账号（含主号，默认 6）: ", "6"))
	} else {
		for {
			fmt.Print("  私钥（直接回车结束）: ")
			k, err := readHidden()
			if err != nil {
				return err
			}
			if k == "" {
				break
			}
			fmt.Println("  " + secretSummary(k))
			keys = append(keys, k)
		}
	}
	pw, err := askPassword(true)
	if err != nil {
		return err
	}
	if err := v.Create(pw, mn, count, keys, label); err != nil {
		return err
	}
	return printSeats(v)
}

func printSeats(v *Vault) error {
	fmt.Println("\n  ✓ 已加密保存。账号：")
	for i, s := range v.Meta() {
		fmt.Printf("    %d. %-8s %s  %s\n", i, map[string]string{"master": "主号", "member": "小号"}[s.Kind], s.Address, s.Label)
	}
	fmt.Println("\n  默认只读；-offline 可离线核对名册。只有 -live 模式可解锁及实付。")
	return nil
}
