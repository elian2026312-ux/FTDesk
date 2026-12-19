package main

import (
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// 凌烟阁决（funtang.gg）Anubis 主网链上合约，chainId 6714。
// 前端 chunk-CO3I3UPU.js / player-wallet-ZHIPLSK5.js 提取，2026-12-19 版本。
// 结算全部在链上：24 席满座开局，合约洗牌分文武两阵各出一帅。
const (
	chainID = 6714

	// 前端硬编码地址（chunk-CO3I3UPU.js）
	arenaStatic    = "0xFf39BF97Df2C382C967adB80356D516247441111" // 主合约：排队/开局/参数
	ftTokenStatic  = "0xFfF115A7a3c811108ec4e1a7D2272a5e862e1111" // FT 代币
	registryStatic = "0xff1aa4615ce1bfde2ccdc3d32d65622db5f51111" // 师承注册
	vestingStatic  = "0xFF16531051A0d5f0b708fd23734908D9c4f81111" // 共建归属
	viewsStatic    = "0xff32dBeA9D475a7Daec1C183b659d760Fb0F1111" // 只读聚合
	coBuildStatic  = "0xffd94a765ff1067813d8714f651bceb744cf1111" // 共建合约
	flgNSStatic    = "0xffffbe730e2cde54d8928d36f547e41deb66aaaa" // fLGNS（只读）
	daiStatic      = "0x83fd06F0846d9D90B3016bF670Efe2E0B11cDe14" // DAI = gas 代币（ERC20）

	entryFeeFT = 90 // 每场报名费 90 FT
)

var (
	Arena    = common.HexToAddress(arenaStatic)
	FT       = common.HexToAddress(ftTokenStatic)
	Registry = common.HexToAddress(registryStatic)
	Vesting  = common.HexToAddress(vestingStatic)
	Views    = common.HexToAddress(viewsStatic)
	CoBuild  = common.HexToAddress(coBuildStatic)
	FLGNS    = common.HexToAddress(flgNSStatic)
	DAI      = common.HexToAddress(daiStatic)
)

// Ledger 是 arena 合约 getter 解析出来的子合约地址（启动时 Resolve 一次）。
type Ledger struct {
	Reward   common.Address // RewardLedger:  arenaClaimableOf / claimArenaRewards
	Banner   common.Address // BannerLedger:  claimMiningRights / gamesPlayedOnDayOf
	Stipend  common.Address // StipendLedger: claimStipend
	Lineage  common.Address // LineageLedger: claimLineageRewards / lineageClaimableOf
	Sect     common.Address // SectLedger:    claimSectRewards / sectClaimableOf
	Treasury common.Address // Treasury:      availableMiningRights
}

func selector(sig string) []byte { return crypto.Keccak256([]byte(sig))[:4] }

var (
	// --- Arena ---
	selCurrentGame   = selector("currentGameId()")
	selWaitingCount  = selector("getWaitingCount()")
	selHasJoined     = selector("hasJoined(address)")
	selInQueue       = selector("inQueue(address)")
	selIsEligible    = selector("isEligible(address)")
	selGetStamina    = selector("getStamina(address)")
	selPlayers       = selector("players(address)")
	selEntryFee      = selector("entryFee()")
	selGenesisUtcDay = selector("genesisUtcDay()")
	selJoinGame      = selector("joinGame()")
	selJoinWithRew   = selector("joinGameWithRewards(uint256)")
	selRewardLedger  = selector("rewardLedger()")
	selBannerLedger  = selector("bannerLedger()")
	selStipendLedger = selector("stipendLedger()")
	selLineageLedger = selector("lineageLedger()")
	selSectLedger    = selector("sectLedger()")
	selTreasury      = selector("treasury()")
	selArenaToken    = selector("token()")
	selArenaVesting  = selector("vesting()")
	selLineageReg    = selector("lineageRegistry()")
	selCoBuildPool   = selector("coBuildPool()")

	// --- FT token (ERC20) ---
	selFTBalanceOf = selector("balanceOf(address)")
	selFTAllowance = selector("allowance(address,address)")
	selFTApprove   = selector("approve(address,uint256)")
	selFTTransfer  = selector("transfer(address,uint256)")

	// --- RewardLedger ---
	selArenaClaimable = selector("arenaClaimableOf(address)")
	selClaimArenaRew  = selector("claimArenaRewards()")

	// --- BannerLedger ---
	selClaimMining = selector("claimMiningRights()")
	selGamesOnDay  = selector("gamesPlayedOnDayOf(address,uint256)")
	selBannerCount = selector("bannerCountOf(address)")
	selActiveCount = selector("activeCountOf(address)")

	// --- StipendLedger ---
	selClaimStipend = selector("claimStipend()")

	// --- LineageLedger ---
	selLineageClaim   = selector("claimLineageRewards()")
	selLineageClaimOf = selector("lineageClaimableOf(address)")
	selPendingLineage = selector("pendingLineageOf(address)")

	// --- SectLedger ---
	selClaimSect   = selector("claimSectRewards()")
	selSectClaimOf = selector("sectClaimableOf(address)")

	// --- Vesting ---
	selVestingClaimable = selector("getClaimable(address)")
	selVestingClaim     = selector("claim()")
	selVestingStartTime = selector("startTime()")
	selPreviewMining    = selector("previewMiningRights(address)")

	// --- Registry（师承，只读） ---
	selMasterOf     = selector("masterOf(address)")
	selSectOf       = selector("sectOf(address)")
	selApprenticeCt = selector("apprenticeCount(address)")
	selDAITransfer  = selector("transfer(address,uint256)")
	selDAIBalanceOf = selector("balanceOf(address)")
	selBind         = selector("bind(uint8,address)")
	selCanBind      = selector("canBind(address,uint8,address)")
)

func wordUint(n *big.Int) []byte {
	w := make([]byte, 32)
	if n != nil {
		b := n.Bytes()
		copy(w[32-len(b):], b)
	}
	return w
}

func wordUint64(n uint64) []byte { return wordUint(new(big.Int).SetUint64(n)) }

func wordAddr(a common.Address) []byte {
	w := make([]byte, 32)
	copy(w[12:], a.Bytes())
	return w
}

func encode(args ...[]byte) []byte {
	var out []byte
	for _, a := range args {
		out = append(out, a...)
	}
	return out
}

func decUint(data []byte, idx int) *big.Int {
	off := idx * 32
	if len(data) < off+32 {
		return big.NewInt(0)
	}
	return new(big.Int).SetBytes(data[off : off+32])
}

func decAddr(data []byte, idx int) common.Address {
	off := idx*32 + 12
	if len(data) < off+20 {
		return common.Address{}
	}
	return common.BytesToAddress(data[off : off+20])
}

func decBool(data []byte, idx int) bool {
	return decUint(data, idx).Sign() != 0
}
