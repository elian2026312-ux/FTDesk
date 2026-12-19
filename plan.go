package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	"math/big"
	"regexp"
	"strings"
	"time"
)

var jobs = map[string]string{"clearArena": "清除选中账号的擂台 FT 授权", "play": "新增对局", "rotate": "自动轮转", "transfer": "定额转入 FT", "fund": "补足 FT / DAI", "claim": "领取收益", "harvest": "领取并归集 FT", "sweep": "归集余额", "bind": "永久拜师", "approve": "授权一场 FT", "prepare": "拜师 + 授权", "deploy": "部署 FT 队伍", "delegate": "委托小号", "revoke": "撤销小号委托", "enroll": "加入链上名册", "drop": "移出链上名册", "teamPlay": "同笔报名", "clearTeam": "清除主号补差授权"}

type deskPlan struct {
	confirmed bool
	Title     string   `json:"title"`
	Master    string   `json:"master"`
	Team      string   `json:"team"`
	Addrs     []string `json:"addrs"`
	Counts    []int    `json:"counts"`
	Total     int      `json:"total"`
	Fee       int      `json:"fee"`
	Skips     []string `json:"skips"`
	Notes     []string `json:"notes"`
	Ticket    string   `json:"ticket,omitempty"`
	query     addrReq
	expires   time.Time
	day       int64
}

var number = regexp.MustCompile(`^[0-9]{1,7}(\.[0-9]{1,18})?$`)

func toWei(s string) (*big.Int, error) {
	if number.MatchString(s) {
		a, b, _ := strings.Cut(s, ".")
		v, ok := new(big.Int).SetString(a+b+strings.Repeat("0", 18-len(b)), 10)
		if ok && v.Sign() > 0 && v.Cmp(new(big.Int).Mul(big.NewInt(1000000), big.NewInt(1e18))) <= 0 {
			return v, nil
		}
	}
	return nil, errors.New("金额须大于 0、不超过 1000000，最多 18 位小数")
}
func planFor(q addrReq, ms []SeatMeta, sn Snapshot, set Settings) (deskPlan, error) {
	p := deskPlan{Title: jobs[q.Action], query: q, day: time.Now().Unix() / 86400}
	fail := func(s string) (deskPlan, error) { return deskPlan{}, errors.New(s) }
	if p.Title == "" {
		return fail("未知操作")
	}
	if err := setRecovery(&p); err != nil {
		return fail(err.Error())
	}
	if !p.cleanup() && (!sn.Ready || time.Now().Unix()-sn.Updated > 90) {
		return fail("请刷新有效链上快照后重试")
	}
	users := map[common.Address]SeatMeta{}
	for _, m := range ms {
		a := common.HexToAddress(m.Address)
		if !common.IsHexAddress(m.Address) || a == (common.Address{}) || users[a].Address != "" {
			return fail("本地名册异常")
		}
		users[a] = m
		if m.Kind == "master" {
			if p.Master != "" {
				return fail("主号不唯一")
			}
			p.Master = m.Address
		}
	}
	if p.detached() && (users[common.HexToAddress(p.Team)].Address != "" || common.HexToAddress(p.Team) == Arena) {
		return fail("回收目标不能是本库账号或擂台")
	}
	if p.Master == "" {
		return fail("请先设置主号")
	}
	if q.Action == "clearTeam" {
		p.Addrs = []string{p.Master}
		p.Counts = []int{1}
		p.Total = 1
		p.Notes = []string{"仅清除主号给指定地址的 FT 额度，非撤销 EIP-7702。未确认的交易请先核对。"}
		return p, nil
	}
	if q.Action == "deploy" {
		p.Addrs = []string{p.Master}
		p.Counts = []int{1}
		p.Total = 1
		p.Notes = []string{"用主号部署实验性 FTTeam V2，支付部署 Gas；不设任何钱包委托。合约未经独立审计，不自动启用。"}
		return p, nil
	}
	play := q.Action == "play" || q.Action == "rotate" || q.Action == "teamPlay"
	strict := play && (q.Mode == "together" || q.Action == "teamPlay")
	if play {
		if q.Rounds < 1 || q.Rounds > 12 || q.Size < 1 || q.Size > 24 || (q.Mode != "flexible" && q.Mode != "together") {
			return fail("场数、分组或入场方式无效")
		}
		if !(sn.Fee > 0 && sn.Fee <= 90) {
			return fail("未取得有效报名费或超过单场 90 FT 上限")
		}
		if strict {
			if q.Mode != "together" || q.Size != 24 || len(q.Addrs) != 24 || sn.Fee != 90 || (q.Action == "teamPlay" && q.Rounds != 1) {
				return fail("等齐打仅限 24 个不同小号、组大小 24、票价 90 FT；不拆单")
			}
			if q.AutoClaim || q.AutoSweep || q.AutoGas {
				return fail("等齐打由主号支付 Gas，本模式不兼办领奖、归集或小号 Gas 补币")
			}
			p.Title = "等齐打 · 24 席同局 · " + p.Title
		}
		if q.AutoSweep && !q.AutoClaim {
			return fail("自动归集前需启用领奖")
		}
		if q.AutoClaim {
			p.Notes = append(p.Notes, "每 6 场和收尾检查领奖")
		}
		if q.AutoSweep {
			p.Notes = append(p.Notes, "完成后归集参赛小号全部可用 FT（含本金）")
		}
	}
	switch q.Action {
	case "fund":
		if q.FT > 0 && big18(q.FT).Sign() <= 0 || q.Gas > 0 && big18(q.Gas).Sign() <= 0 || q.FT < 0 || q.FT > 1e6 || q.Gas < 0 || q.Gas > 1000 || (q.FT == 0 && q.Gas == 0) {
			return fail("补足目标无效")
		}
		p.Notes = append(p.Notes, fmt.Sprintf("每个小号补到 %g FT / %g DAI，只补差额。", q.FT, q.Gas))
	case "transfer":
		if _, err := toWei(q.Amount); err != nil {
			return fail(err.Error())
		}
	case "bind", "prepare":
		if q.SectStart < 0 || q.SectStart > 23 {
			return fail("起始宗门 0–23")
		}
		p.Notes = append(p.Notes, fmt.Sprintf("尚未拜师的小号将永久拜主号，宗门从 %d 起依次分配，已绑定跳过，不自动充 Gas。", q.SectStart))
	case "sweep":
		if !q.SweepFT && !q.SweepGas {
			return fail("未选择归集资产")
		}
		if q.SweepFT {
			p.Notes = append(p.Notes, "全部可用 FT（含本金）转至主号")
		}
		if q.SweepGas {
			p.Notes = append(p.Notes, "回收 DAI，预留 0.03 DAI 和本次 Gas")
		}
	case "harvest":
		p.Notes = append(p.Notes, "领取收益后把小号全部可用 FT（含本金）转到主号，不转 DAI")
	case "delegate":
		p.Notes = append(p.Notes, "持久 EIP-7702 授权：主号可用小号 FT 向固定擂台报名（每次最多 90 FT），直至撤销。仅限已校验的本版合约，不覆盖外部委托。")
	case "clearArena":
		p.Notes = append(p.Notes, "只把选中账号对固定擂台的 FT 额度设为零，各自付 Gas，不撤销 7702。")
	case "revoke":
		p.Notes = append(p.Notes, "只清除指定目标的委托，不改变师承或历史代币授权。")
	}
	if q.Action == "prepare" || q.Action == "approve" {
		p.Notes = append(p.Notes, "仅从零授权 90 FT；超额或不足的旧额度请先清零。")
	}
	rows := map[common.Address]SeatView{}
	for _, v := range sn.Seats {
		rows[common.HexToAddress(v.Address)] = v
	}
	var estFT, estGas float64
	seen := map[common.Address]bool{}
	for _, id := range q.Addrs {
		a := common.HexToAddress(id)
		m, ok := users[a]
		if !common.IsHexAddress(id) || !ok || seen[a] {
			return fail("无效、重复或非本地账号")
		}
		seen[a] = true
		v, read := rows[a]
		count := 1
		reason := ""
		master := m.Kind == "master"
		if master && ((play || q.Action == "prepare" || q.Action == "approve") && !set.MasterPlay || q.Action == "sweep" || q.Action == "transfer" || q.Action == "fund" || q.Action == "bind" || q.Action == "delegate" || q.Action == "revoke" || q.Action == "enroll" || q.Action == "drop" || strict) {
			if strict {
				return fail("等齐打主号仅代付，请只选 24 个小号")
			}
			reason = "主号不参与该操作"
		} else if play {
			count = q.Rounds
			if q.Action == "rotate" {
				count -= int(v.Games)
			}
			count = min(count, 12-int(v.Games), int(v.Stamina))
			switch {
			case !read || v.Err != "" || v.Games < 0 || v.Stamina < 0 || v.Claimable < 0 || v.FT < 0:
				reason = "快照不完整"
			case !strict && (v.Approved > 90 || v.Approved < 0 || v.Approved > 0 && v.Approved+v.Claimable < sn.Fee):
				reason = "先核实并清零异常的擂台授权"
			case count <= 0:
				reason = "达标或无体力"
			case v.InQueue && (strict || q.Action == "play" && q.Rounds == 1):
				reason = "已排队"
			case v.DAI < 0:
				reason = "Gas 余额未知"
			case !strict && v.DAI == 0 && (!q.AutoGas || master):
				reason = "没有可用 Gas，请先核对补差开关"
			case strict && (!common.IsHexAddress(v.Delegation) || common.HexToAddress(v.Delegation) == (common.Address{})):
				reason = "未确认有效委托"
			case strict && v.FT < 90 && !q.TopUp:
				reason = "同笔报名需 90 FT 钱包余额"
			case v.FT+v.Claimable < sn.Fee && (!q.TopUp || master):
				reason = "首场 FT 不足"
			case strict && (!v.Enrolled || !v.RosterKnown):
				reason = "不在队伍名册"
			}
			if strict && reason == "" && (len(p.Counts) > 0 && count != p.Counts[0] || count != q.Rounds && q.Action != "rotate" || q.Action == "rotate" && count != q.Rounds-int(v.Games)) {
				reason = "剩余场数不齐或体力不足，不能中途减员"
			}
			if strict && reason != "" {
				return fail(short(a) + " · " + reason + "，整组停止")
			}
		}
		if reason != "" {
			p.Skips = append(p.Skips, short(a)+" · "+reason)
			continue
		}
		if !master {
			switch q.Action {
			case "play", "rotate", "teamPlay":
				if q.TopUp {
					estFT += max(0, 90-v.FT)
				}
			case "fund":
				if !read || q.FT > 0 && v.FT < 0 || q.Gas > 0 && v.DAI < 0 {
					return fail("无法核对补差金额，请刷新钱包余额")
				}
				estFT += max(0, q.FT-max(0, v.FT))
				estGas += max(0, q.Gas-max(0, v.DAI))
			case "harvest", "sweep":
				if !read || ((q.SweepFT || q.Action == "harvest") && v.FT < 0) || (q.SweepGas && v.DAI < 0) {
					return fail("归集余额未知，先刷新再操作")
				}
				if q.SweepFT || q.Action == "harvest" {
					estFT += v.FT
				}
				if q.SweepGas {
					estGas += v.DAI
				}
			}
		}
		p.Addrs = append(p.Addrs, m.Address)
		p.Counts = append(p.Counts, count)
		p.Total += count
	}
	if p.Total == 0 {
		if len(p.Skips) > 0 {
			return fail("没有可执行账号：" + strings.Join(p.Skips[:min(3, len(p.Skips))], "；"))
		}
		return fail("请先选择账号")
	}
	switch q.Action {
	case "fund":
		p.Notes = append(p.Notes, fmt.Sprintf("快照预计补差 %g FT / %g DAI；余额变动时按目标重算，合计上限 %g FT / %g DAI，另计 Gas。", estFT, estGas, q.FT*float64(p.Total), q.Gas*float64(p.Total)))
	case "harvest", "sweep":
		p.Notes = append(p.Notes, fmt.Sprintf("当前所选归集资产约 %.6f FT / %.6f DAI，实际按执行时余额、到账奖励和预留重算。", estFT, estGas))
	}
	if play {
		p.Fee = p.Total * 90
		if q.Action == "rotate" {
			p.Notes = append(p.Notes, fmt.Sprintf("每组最多 %d 号轮转，今日打到 %d 场，不额外补位。", q.Size, q.Rounds))
		} else if q.Action == "play" {
			p.Notes = append(p.Notes, fmt.Sprintf("每号最多新增 %d 场，每组最多 %d 号。", q.Rounds, q.Size))
		}
		if strict {
			p.Notes = append(p.Notes, fmt.Sprintf("每轮仅一笔报名，空队列、局号和席位受 V2 合约约束。主号付 Gas，24 号各用 90 FT，不扣擂台奖励，最多 %d 轮。整笔失败仍可能产生 Gas；不保证中奖或回本。", p.Counts[0]))
			if q.TopUp {
				p.Notes = append(p.Notes, fmt.Sprintf("首轮预计补 %g FT。每轮按实际余额精确授权 V2 从主号补差，最高 2160 FT/轮、全程最多 %d FT，不是预存。超时或回滚可能留下授权，请核查并清除。", estFT, p.Fee))
			}
			return p, nil
		}
		if q.AutoGas {
			p.Notes = append(p.Notes, fmt.Sprintf("Gas 补差：按每笔估算和余额，主号每小号每场最多补 0.05 DAI，整批最多 %.2f DAI（转账手续费另计）。余额视图不一致、超限或估算失败就停。", float64(p.Total)*.05))
		}
		p.Notes = append(p.Notes, "报名费上限含奖励抵扣；必要时按本局现金需求授权 FT。不同交易不保证同局。")
		if q.TopUp {
			p.Notes = append(p.Notes, fmt.Sprintf("每局前将小号钱包余额补到 90 FT，奖励抵扣实际票价，不降低补款目标。首轮预计补 %g FT，全部轮次最高 %d FT，不是预存。", estFT, p.Fee))
		}
	}
	if q.Action == "transfer" {
		v, _ := toWei(q.Amount)
		v.Mul(v, big.NewInt(int64(p.Total)))
		p.Notes = append(p.Notes, fmt.Sprintf("每号追加 %s FT，共 %s FT，不是补差。", q.Amount, new(big.Rat).SetFrac(v, big.NewInt(1e18)).FloatString(18)))
	}
	return p, nil
}
func (p deskPlan) passes(ctx context.Context, size int, fn func(int, []int) error) error {
	if size < 1 || size > 24 {
		return errors.New("分组 1–24")
	}
	for pass := 1; ; pass++ {
		var ids []int
		for i, n := range p.Counts {
			if n >= pass {
				ids = append(ids, i)
			}
		}
		if len(ids) == 0 {
			return ctx.Err()
		}
		for len(ids) > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			n := min(size, len(ids))
			if err := fn(pass, ids[:n]); err != nil {
				return err
			}
			ids = ids[n:]
		}
	}
}
