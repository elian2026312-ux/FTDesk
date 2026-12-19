package main

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

// Game 持有链客户端与解析后的合约地址集合。
type Game struct {
	ch *Chain
	// Set only on a private worker copy, never on the shared Game.
	funding *roundAccount
	ledger  Ledger
	day0    *big.Int // genesisUtcDay，UTC 日序号基准
}

func NewGame(ch *Chain) *Game { return &Game{ch: ch} }

// Resolve 从 arena 合约 getter 拉取全部子合约地址，并做一致性校验。
func (g *Game) Resolve(ctx context.Context) error {
	get := func(sel []byte) (common.Address, error) {
		r, err := g.ch.Call(ctx, Arena, sel)
		if err != nil {
			return common.Address{}, err
		}
		return decAddr(r, 0), nil
	}
	var err error
	fields := []struct {
		sel []byte
		dst *common.Address
	}{
		{selRewardLedger, &g.ledger.Reward},
		{selBannerLedger, &g.ledger.Banner},
		{selStipendLedger, &g.ledger.Stipend},
		{selLineageLedger, &g.ledger.Lineage},
		{selSectLedger, &g.ledger.Sect},
		{selTreasury, &g.ledger.Treasury},
	}
	for _, f := range fields {
		if *f.dst, err = get(f.sel); err != nil {
			return fmt.Errorf("解析子合约失败: %w", err)
		}
	}
	// 一致性校验（与前端 Lt() 同款断言）
	check := func(name string, got common.Address, want common.Address) error {
		if want != (common.Address{}) && got != want {
			return fmt.Errorf("%s 地址不符: 链上 %s ≠ 前端 %s", name, got.Hex(), want.Hex())
		}
		return nil
	}
	mustAddr := func(sel []byte) common.Address {
		a, _ := get(sel)
		return a
	}
	if err := check("token", mustAddr(selArenaToken), FT); err != nil {
		return err
	}
	if err := check("vesting", mustAddr(selArenaVesting), Vesting); err != nil {
		return err
	}
	if err := check("registry", mustAddr(selLineageReg), Registry); err != nil {
		return err
	}
	if err := check("coBuild", mustAddr(selCoBuildPool), CoBuild); err != nil {
		return err
	}
	if g.day0, err = g.callUint(ctx, Arena, selGenesisUtcDay); err != nil {
		return fmt.Errorf("读 genesisUtcDay 失败: %w", err)
	}
	return nil
}

func (g *Game) call(ctx context.Context, to common.Address, data []byte) ([]byte, error) {
	b, err := g.ch.Call(ctx, to, data)
	if err == nil && (len(b) < 32 || len(b)%32 != 0) {
		return nil, fmt.Errorf("合约查询返回不完整")
	}
	return b, err
}

func (g *Game) callUint(ctx context.Context, to common.Address, data []byte) (*big.Int, error) {
	r, err := g.call(ctx, to, data)
	if err != nil {
		return nil, err
	}
	return decUint(r, 0), nil
}

func (g *Game) callAddr(ctx context.Context, to common.Address, data []byte) (common.Address, error) {
	r, err := g.call(ctx, to, data)
	if err != nil {
		return common.Address{}, err
	}
	return decAddr(r, 0), nil
}

// --- Arena 视图 ---

func (g *Game) CurrentGameID(ctx context.Context) (*big.Int, error) {
	return g.callUint(ctx, Arena, selCurrentGame)
}

func (g *Game) WaitingCount(ctx context.Context) (*big.Int, error) {
	return g.callUint(ctx, Arena, selWaitingCount)
}

func (g *Game) EntryFee(ctx context.Context) (*big.Int, error) {
	return g.callUint(ctx, Arena, selEntryFee)
}

// GameDay 返回链上"第几天"：UTC 日序号 - genesisUtcDay。
func (g *Game) GameDay() *big.Int {
	now := big.NewInt(time.Now().Unix() / 86400)
	return new(big.Int).Sub(now, g.day0)
}

// PlayerState 汇总一个钱包的对局资格状态。
type PlayerState struct {
	InQueue     bool
	HasJoined   bool
	Eligible    bool
	Stamina     *big.Int
	ArenaCredit *big.Int // RewardLedger 可抵报名费的 FT
	FTBalance   *big.Int
	FTAllowance *big.Int
	GamesToday  *big.Int
	Master      common.Address // 师承（可为 0）
	Sect        *big.Int
	DiscipleCnt *big.Int
}

func (g *Game) PlayerState(ctx context.Context, addr common.Address) (*PlayerState, error) {
	call := func(to common.Address, sel []byte) ([]byte, error) {
		return g.call(ctx, to, encode(sel, wordAddr(addr)))
	}
	st := &PlayerState{}

	rInQ, err := call(Arena, selInQueue)
	if err != nil {
		return nil, fmt.Errorf("inQueue: %w", err)
	}
	rJoin, err := call(Arena, selHasJoined)
	if err != nil {
		return nil, fmt.Errorf("hasJoined: %w", err)
	}
	rElig, err := call(Arena, selIsEligible)
	if err != nil {
		return nil, fmt.Errorf("isEligible: %w", err)
	}
	rStam, err := call(Arena, selGetStamina)
	if err != nil {
		return nil, fmt.Errorf("getStamina: %w", err)
	}
	st.InQueue = decBool(rInQ, 0)
	st.HasJoined = decBool(rJoin, 0)
	st.Eligible = decBool(rElig, 0)
	st.Stamina = decUint(rStam, 0)

	// 次要信息，失败不阻塞主流程
	if r, e := call(g.ledger.Reward, selArenaClaimable); e == nil {
		st.ArenaCredit = decUint(r, 0)
	}
	if r, e := call(FT, selFTBalanceOf); e == nil {
		st.FTBalance = decUint(r, 0)
	}
	allowData := encode(selFTAllowance, wordAddr(addr), wordAddr(Arena))
	if r, e := g.call(ctx, FT, allowData); e == nil {
		st.FTAllowance = decUint(r, 0)
	}
	dayData := encode(selGamesOnDay, wordAddr(addr), wordUint(g.GameDay()))
	if r, e := g.call(ctx, g.ledger.Banner, dayData); e == nil {
		st.GamesToday = decUint(r, 0)
	}
	if r, e := call(Registry, selMasterOf); e == nil {
		st.Master = decAddr(r, 0)
	}
	if r, e := call(Registry, selSectOf); e == nil {
		st.Sect = decUint(r, 0)
	}
	if r, e := call(Registry, selApprenticeCt); e == nil {
		st.DiscipleCnt = decUint(r, 0)
	}
	return st, nil
}
