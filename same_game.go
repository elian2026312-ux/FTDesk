package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
	"log"
	"math/big"
	"time"
)

func (e *Engine) teamAllowance(ctx context.Context, owner, team common.Address) (*big.Int, error) {
	b := readSet{}
	n := b.word(FT, selFTAllowance, wordAddr(owner), wordAddr(team))
	if err := b.read(ctx, e.ch); err != nil {
		return nil, err
	}
	return nword(n), nil
}
func (e *Engine) setGap(parent, ctx context.Context, m *Wallet, team common.Address, n *big.Int, check func(context.Context) error) error {
	prior, err := e.teamAllowance(ctx, m.Address, team)
	if err != nil {
		return err
	}
	if n.Sign() > 0 && prior.Sign() != 0 {
		return errors.New("主号已有授权，拒绝覆盖")
	}
	if n.Cmp(prior) == 0 {
		return nil
	}
	if n.Sign() < 0 || n.Cmp(big18(2160)) > 0 {
		return errors.New("补款额度无效")
	}
	data := encode(selFTApprove, wordAddr(team), wordUint(n))
	out, err := e.ch.CallFrom(ctx, m.Address, FT, data)
	if err != nil || len(out) != 32 || decUint(out, 0).Cmp(big.NewInt(1)) != 0 {
		return errors.New("主号补差授权模拟失败")
	}
	if _, err = e.checkedTeamTx(parent, ctx, m, &FT, data, nil, check); err != nil {
		return err
	}
	after, err := e.teamAllowance(parent, m.Address, team)
	if err != nil || after.Cmp(n) != 0 {
		return errors.New("授权变化未确认")
	}
	return nil
}
func (e *Engine) clearGap(ctx context.Context, j *Job, m *Wallet, team common.Address) error {
	if err := e.setGap(ctx, ctx, m, team, new(big.Int), nil); err != nil {
		return err
	}
	e.progress(j, 1, "主号补差授权已核为零")
	return nil
}
func (b *readSet) readGroup(ctx context.Context, e *Engine, master, team common.Address) error {
	ownerCode := b.add("eth_getCode", master)
	implementation := b.add("eth_getCode", team)
	if err := b.strictRead(ctx, e.ch, nil); err != nil {
		return err
	}
	if len(*ownerCode) != 0 || !matchesTeam(*implementation, team, master) || common.HexToAddress(e.teamID()) != team {
		return errors.New("主号委托、队伍代码或绑定关系变化")
	}
	return nil
}
func (e *Engine) groupReady(ctx context.Context, p deskPlan, as []common.Address, owner, team common.Address, prior []uint64) ([]uint64, *big.Int, error) {
	if !common.IsHexAddress(p.Master) || common.HexToAddress(p.Master) != owner || common.HexToAddress(p.Team) != team || !p.strict24() || p.query.Mode != "together" || p.query.Size != 24 || len(as) != 24 || len(p.Counts) != 24 || p.Counts[0] < 1 || p.Counts[0] > 12 || p.Team != e.teamID() || len(p.Addrs) != 24 || p.Total != p.Counts[0]*24 || p.query.AutoClaim || p.query.AutoGas || p.query.AutoSweep {
		return nil, nil, errors.New("整组参数异常，不拆单")
	}
	if p.day != time.Now().Unix()/86400 {
		return nil, nil, errors.New("日期已变")
	}
	b := readSet{}
	fee := b.word(Arena, selEntryFee)
	bal := b.word(FT, selFTBalanceOf, wordAddr(owner))
	allow := b.word(FT, selFTAllowance, wordAddr(owner), wordAddr(team))
	day := e.g.GameDay()
	seen := map[common.Address]bool{}
	rows := make([]racingSeat, len(as))
	for i, a := range as {
		if a == (common.Address{}) || a == owner || a == team || seen[a] || p.Counts[i] != p.Counts[0] || common.HexToAddress(p.Addrs[i]) != a {
			return nil, nil, errors.New("账号重复、次序或场次不符")
		}
		seen[a] = true
		r := b.status(e.g, a, day)
		r.ft = b.word(FT, selFTBalanceOf, wordAddr(a))
		r.stamina = b.word(Arena, selGetStamina, wordAddr(a))
		r.enrolled = b.word(team, selector("member(address)"), wordAddr(a))
		r.code = b.add("eth_getCode", a)
		rows[i] = r
	}
	if err := b.readGroup(ctx, e, owner, team); err != nil {
		return nil, nil, err
	}
	if nword(fee).Cmp(entryFee) != 0 {
		return nil, nil, errors.New("票价变更")
	}
	if nword(allow).Sign() != 0 {
		return nil, nil, errors.New("主号有旧补差授权，先核对交易，必要时在设置中清除")
	}
	budget := new(big.Int)
	before := make([]uint64, len(as))
	for i, r := range rows {
		in, n, x := r.state()
		to, ok := types.ParseDelegation(*r.code)
		if x != nil || in || n >= 12 || nword(r.stamina).Sign() <= 0 || nword(r.enrolled).Cmp(big.NewInt(1)) != 0 || !ok || to != team {
			return nil, nil, fmt.Errorf("%s 未就绪，请核实战绩、体力、委托与名册", short(as[i]))
		}
		if prior != nil && prior[i]+1 != n || p.query.Action == "rotate" && n >= uint64(p.query.Rounds) {
			return nil, nil, errors.New("战绩变化或已达标，整组停止")
		}
		before[i] = n
		budget.Add(budget, gap(entryFee, nword(r.ft)))
	}
	if budget.Sign() > 0 && !p.query.TopUp || budget.Cmp(nword(bal)) > 0 {
		return nil, nil, errors.New("小号或主号 FT 不足，未授权补足或余额不够")
	}
	return before, budget, nil
}
func (e *Engine) emptyWindow(ctx context.Context, day int64) (*big.Int, error) {
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if time.Now().Unix()/86400 != day {
			return nil, errors.New("已跨日")
		}
		b := readSet{}
		q := b.word(Arena, selWaitingCount)
		n := b.word(Arena, selCurrentGame)
		if err := b.strictRead(ctx, e.ch, nil); err != nil {
			return nil, err
		}
		if !nword(n).IsUint64() || nword(q).Cmp(big.NewInt(24)) >= 0 {
			return nil, errors.New("队列数据异常")
		}
		if nword(q).Sign() == 0 {
			return nword(n), nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
}

var gameOpened = crypto.Keccak256Hash([]byte("GameStarted(uint256,address[])"))
var gameClosed = crypto.Keccak256Hash([]byte("GameSettled(uint256)"))

// Membership must match as a set, not in address or draw order.
func openMatches(r *types.Receipt, game *big.Int, as []common.Address) bool {
	if len(as) != 24 || r == nil || r.Status != 1 || r.BlockNumber == nil || !r.BlockNumber.IsUint64() || r.BlockHash == (common.Hash{}) || r.TxHash == (common.Hash{}) {
		return false
	}
	found := false
	for _, l := range r.Logs {
		if l == nil || l.Address != Arena || len(l.Topics) == 0 || l.Topics[0] != gameOpened {
			continue
		}
		if found || l.Removed || l.BlockHash != r.BlockHash || l.BlockNumber != r.BlockNumber.Uint64() || l.TxHash != r.TxHash || len(l.Topics) != 2 || l.Topics[1] != common.BigToHash(game) || len(l.Data) != 26*32 || decUint(l.Data, 0).Cmp(big.NewInt(32)) != 0 || decUint(l.Data, 1).Cmp(big.NewInt(24)) != 0 {
			return false
		}
		want := map[common.Address]bool{}
		for _, a := range as {
			want[a] = true
		}
		for i := range 24 {
			a := decAddr(l.Data, i+2)
			if !want[a] || a == (common.Address{}) || decUint(l.Data, i+2).BitLen() > 160 {
				return false
			}
			delete(want, a)
		}
		found = true
	}
	return found
}

// After openMatches the opening log is unique. TxIndex and Index must
// agree with both the receipt and the direction of the event sequence.
func opening(r *types.Receipt) *types.Log {
	for _, l := range r.Logs {
		if l != nil && l.Address == Arena && len(l.Topics) > 0 && l.Topics[0] == gameOpened {
			return l
		}
	}
	return nil
}
func ordered(r *types.Receipt, closed types.Log) bool {
	start := opening(r)
	if start == nil || start.TxIndex != r.TransactionIndex {
		return false
	}
	if closed.BlockNumber != start.BlockNumber {
		return closed.BlockNumber > start.BlockNumber && closed.TxHash != start.TxHash && closed.BlockHash != start.BlockHash
	}
	if closed.BlockHash != start.BlockHash || closed.Index <= start.Index {
		return false
	}
	if closed.TxHash != start.TxHash {
		return closed.TxIndex > start.TxIndex
	}
	if closed.TxIndex != start.TxIndex {
		return false
	}
	// A same-transaction close must also appear in the opening receipt.
	for _, l := range r.Logs {
		if l != nil && !l.Removed && l.Address == Arena && l.Index == closed.Index && l.TxIndex == closed.TxIndex && l.TxHash == closed.TxHash && l.BlockHash == closed.BlockHash && l.BlockNumber == closed.BlockNumber && len(l.Data) == 0 && len(l.Topics) == 2 && len(closed.Topics) == 2 && l.Topics[0] == gameClosed && l.Topics[1] == closed.Topics[1] {
			return true
		}
	}
	return false
}

// Re-read all three proofs from one endpoint in one round trip. A contradiction
// must not be retried as a transport error against another (possibly stale) node.
func (e *Engine) verifySettlement(ctx context.Context, r *types.Receipt, id *big.Int, as []common.Address, seen types.Log) error {
	return e.verifySettlementAt(ctx, r, id, as, seen, e.ch.client(), snapshotBlock{Number: hexutil.Uint64(seen.BlockNumber), Hash: seen.BlockHash})
}

func (e *Engine) verifySettlementAt(ctx context.Context, r *types.Receipt, id *big.Int, as []common.Address, seen types.Log, cl *ethclient.Client, scores snapshotBlock) error {
	var again *types.Receipt
	var logs []types.Log
	var header, scoreHeader snapshotBlock
	height := hexutil.EncodeUint64(seen.BlockNumber)
	filter := map[string]any{"address": Arena, "fromBlock": height, "toBlock": height, "topics": []common.Hash{gameClosed, common.BigToHash(id)}}
	checks := []rpc.BatchElem{
		{Method: "eth_getTransactionReceipt", Args: []any{r.TxHash}, Result: &again},
		{Method: "eth_getLogs", Args: []any{filter}, Result: &logs},
		{Method: "eth_getBlockByNumber", Args: []any{height, false}, Result: &header},
	}
	if uint64(scores.Number) > seen.BlockNumber {
		checks = append(checks, rpc.BatchElem{Method: "eth_getBlockByNumber", Args: []any{hexutil.EncodeUint64(uint64(scores.Number)), false}, Result: &scoreHeader})
	} else if uint64(scores.Number) != seen.BlockNumber || scores.Hash != seen.BlockHash {
		return errors.New("结算与战绩快照不一致")
	}
	if cl == nil || cl != e.ch.client() {
		return errors.New("结算复查时节点已切换，暂停")
	}
	verify, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := cl.Client().BatchCallContext(verify, checks); err != nil {
		return fmt.Errorf("结算复查失败：%w", err)
	}
	for _, item := range checks {
		if item.Error != nil {
			return fmt.Errorf("结算复查 %s：%w", item.Method, item.Error)
		}
	}
	if !openMatches(r, id, as) || !openMatches(again, id, as) || !ordered(r, seen) || !ordered(again, seen) || again.TransactionIndex != r.TransactionIndex || opening(again).Index != opening(r).Index || again.TxHash != r.TxHash || again.BlockHash != r.BlockHash || again.BlockNumber.Cmp(r.BlockNumber) != 0 {
		return errors.New("开局回执不再一致，暂停")
	}
	if len(logs) != 1 {
		return errors.New("结算已消失或不唯一")
	}
	l := logs[0]
	if l.Removed || l.Address != Arena || len(l.Topics) != 2 || l.Topics[0] != gameClosed || l.Topics[1] != common.BigToHash(id) || l.BlockNumber != seen.BlockNumber || l.BlockHash != seen.BlockHash || l.TxHash != seen.TxHash || l.Index != seen.Index || l.TxIndex != seen.TxIndex || len(l.Data) != 0 {
		return errors.New("结算事件发生变化，停止")
	}
	if uint64(header.Number) != seen.BlockNumber || header.Hash != seen.BlockHash {
		return errors.New("结算区块已变，停止")
	}
	if cl != e.ch.client() || scores.Number > header.Number && scoreHeader != scores {
		return errors.New("结算节点或战绩快照已变，停止")
	}
	return verify.Err()
}
func (e *Engine) proveGame(ctx context.Context, r *types.Receipt, id *big.Int, as []common.Address, before []uint64, day int64) (uint64, error) {
	if !openMatches(r, id, as) {
		return 0, errors.New("回执中没有唯一且一致的 24 人开局名单，停止核对")
	}
	log.Printf("区块 %s · 第 %s 局 · 24 席同笔已核对，等待结算", r.BlockNumber, id)
	wait, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	q := ethereum.FilterQuery{Addresses: []common.Address{Arena}, FromBlock: r.BlockNumber, Topics: [][]common.Hash{{gameClosed}, {common.BigToHash(id)}}}
	var observed *types.Log
	var source *ethclient.Client
	for {
		if wait.Err() != nil {
			return 0, wait.Err()
		}
		if day != time.Now().Unix()/86400 {
			return 0, errors.New("已跨日，需核对上局")
		}
		if observed == nil {
			var logs []types.Log
			err := e.ch.retry(wait, func(c context.Context, cl *ethclient.Client) error {
				source = cl
				var err error
				logs, err = cl.FilterLogs(c, q)
				return err
			})
			if err != nil {
				return 0, err
			}
			if len(logs) > 1 {
				return 0, errors.New("结算记录重复")
			}
			if len(logs) == 1 {
				l := logs[0]
				if l.Address != Arena || l.Removed || len(l.Topics) != 2 || l.Topics[0] != gameClosed || l.Topics[1] != common.BigToHash(id) || l.BlockNumber < r.BlockNumber.Uint64() || l.BlockHash == (common.Hash{}) || l.TxHash == (common.Hash{}) {
					return 0, errors.New("结算事件不匹配")
				}
				if len(l.Data) != 0 || !ordered(r, l) {
					return 0, errors.New("结算顺序、区块或数据与开局不符")
				}
				observed = &l
			}
		}
		if observed != nil {
			b := readSet{}
			states := make([]racingSeat, 24)
			for i, a := range as {
				states[i] = b.status(e.g, a, e.g.GameDay())
			}
			if source != e.ch.client() {
				return 0, errors.New("结算节点已切换，停止")
			}
			anchor := snapshotBlock{Number: hexutil.Uint64(observed.BlockNumber), Hash: observed.BlockHash}
			if err := b.strictRead(wait, e.ch, &anchor); err != nil {
				return 0, err
			}
			complete := true
			for i, s := range states {
				in, n, err := s.state()
				if err != nil || n > before[i]+1 {
					return 0, errors.New("战绩异常，不再报名")
				}
				if in || n != before[i]+1 {
					complete = false
				}
			}
			if complete {
				if err := e.verifySettlementAt(wait, r, id, as, *observed, source, b.head); err != nil {
					return 0, err
				}
				if day != time.Now().Unix()/86400 {
					return 0, errors.New("已跨日，核对结算")
				}
				return observed.BlockNumber, wait.Err()
			}
		}
		select {
		case <-wait.Done():
			return 0, wait.Err()
		case <-time.After(600 * time.Millisecond):
		}
	}
}
func (e *Engine) groupRounds(ctx context.Context, j *Job, p deskPlan, as []common.Address, m *Wallet, team common.Address) error {
	var before []uint64
	if len(p.Counts) != 24 {
		return errors.New("需要整组 24 人")
	}
	for index := 0; index < p.Counts[0]; index++ {
		start := time.Now()
		var need *big.Int
		var err error
		before, need, err = e.groupReady(ctx, p, as, m.Address, team, before)
		if err != nil {
			return err
		}
		e.progress(j, index*24, fmt.Sprintf("第 %d 轮 · 等空队列（最长 3 分钟）", index+1))
		r, id, err := e.submitOne(ctx, p, as, m, team, need, before)
		if err != nil {
			return fmt.Errorf("等齐打停止，核对交易及主号补差授权，不重发：%w", err)
		}
		height, err := e.proveGame(ctx, r, id, as, before, p.day)
		if err != nil {
			return fmt.Errorf("结算未核实，禁止重发：%w", err)
		}
		msg := fmt.Sprintf("第 %s 局已结算 · 开局区块 %s · 结算区块 %d · 24/24 · 本轮 %.1f 秒", id, r.BlockNumber, height, time.Since(start).Seconds())
		e.progress(j, (index+1)*24, msg)
		log.Print(msg)
	}
	return ctx.Err()
}

// Reject a changed roster baseline or a changed cash requirement after waiting.
// The simulation and contract still enforce empty queue, fee, membership and exact allowances.
func (e *Engine) checkSeatsAtSign(ctx context.Context, p deskPlan, as []common.Address, before []uint64, m, team common.Address, need, allowed, game *big.Int) error {
	if len(as) != 24 || len(before) != 24 || p.day != time.Now().Unix()/86400 || p.Team != e.teamID() {
		return errors.New("签名前队伍或日期已变")
	}
	b := readSet{}
	fee := b.word(Arena, selEntryFee)
	master := b.word(FT, selFTBalanceOf, wordAddr(m))
	allowance := b.word(FT, selFTAllowance, wordAddr(m), wordAddr(team))
	day := e.g.GameDay()
	seats := make([]racingSeat, len(as))
	for i, a := range as {
		s := b.status(e.g, a, day)
		s.ft = b.word(FT, selFTBalanceOf, wordAddr(a))
		s.stamina = b.word(Arena, selGetStamina, wordAddr(a))
		s.enrolled = b.word(team, selector("member(address)"), wordAddr(a))
		s.code = b.add("eth_getCode", a)
		seats[i] = s
	}
	waiting := b.word(Arena, selWaitingCount)
	current := b.word(Arena, selCurrentGame)
	if err := b.readGroup(ctx, e, m, team); err != nil {
		return err
	}
	if nword(waiting).Sign() != 0 || nword(current).Cmp(game) != 0 || nword(fee).Cmp(entryFee) != 0 || nword(allowance).Cmp(allowed) != 0 || nword(master).Cmp(need) < 0 {
		return errors.New("签名前队列、局号、票价、余额或授权已变")
	}
	gapNow := new(big.Int)
	for i, s := range seats {
		to, ok := types.ParseDelegation(*s.code)
		if !ok || to != team || nword(s.enrolled).Cmp(big.NewInt(1)) != 0 {
			return fmt.Errorf("第 %d 席委托或名册变化，拒绝签名", i+1)
		}
		in, n, x := s.state()
		if x != nil || in || n != before[i] || n >= 12 || nword(s.stamina).Sign() <= 0 || p.query.Action == "rotate" && n >= uint64(p.query.Rounds) {
			return errors.New("等候期间战绩、排队或体力已变化")
		}
		gapNow.Add(gapNow, gap(entryFee, nword(s.ft)))
	}
	if gapNow.Cmp(need) != 0 || p.day != time.Now().Unix()/86400 {
		return errors.New("签名前补差额或日期已变")
	}
	return ctx.Err()
}
func (e *Engine) submitOne(ctx context.Context, p deskPlan, as []common.Address, m *Wallet, team common.Address, need *big.Int, before []uint64) (*types.Receipt, *big.Int, error) {
	cut := time.Unix((p.day+1)*86400-1, 0)
	window, cancel := context.WithDeadline(ctx, minTime(time.Now().Add(3*time.Minute), cut))
	defer cancel()
	return e.submitUntil(ctx, window, p, as, m, team, need, before)
}
func (e *Engine) submitUntil(ctx, window context.Context, p deskPlan, as []common.Address, m *Wallet, team common.Address, need *big.Int, before []uint64) (*types.Receipt, *big.Int, error) {
	cut := time.Unix((p.day+1)*86400-1, 0)
	previous, err := e.emptyWindow(window, p.day)
	if err != nil {
		return nil, nil, err
	}
	check := func(expected *big.Int) func(context.Context) error {
		return func(c context.Context) error {
			return e.checkSeatsAtSign(c, p, as, before, m.Address, team, need, expected, previous)
		}
	}
	if need.Sign() > 0 {
		if !p.query.TopUp {
			return nil, nil, errors.New("未经确认不补款")
		}
		log.Printf("本轮需要主号授权 %.8f FT · 仅本轮差额", ftf(need))
		if err = e.setGap(ctx, window, m, team, need, check(new(big.Int))); err != nil {
			return nil, nil, err
		}
		previous, err = e.emptyWindow(window, p.day)
		if err != nil {
			return nil, nil, err
		}
	}
	until := min(time.Now().Unix()+30, cut.Unix())
	if until <= time.Now().Unix() {
		return nil, nil, errors.New("临近跨日")
	}
	payload := encode(selector("join24(address[],uint256,uint256,uint256)"), wordUint64(128), wordUint(previous), wordUint(need), wordUint64(uint64(until)), teamSeats(as))
	r, err := e.checkedTeamTx(ctx, window, m, &team, payload, nil, check(need))
	if err != nil {
		return nil, nil, err
	}
	return r, new(big.Int).Add(previous, big.NewInt(1)), nil
}
func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
