# 凌烟阁决 · FTDesk RC2 本地编译版

只含 FT 控制台。没有 Mac/Windows 可执行程序、`.command`、原擂台、第三方壁纸、钱包或用户配置。保留了 FT 逐局补差与实验性 7702 功能。它不是游戏官方客户端，也不是只读预览。**这份代码可以签名并转移资金。** 自己编译不代表代码或合约经过安全审计。

## 在另一台 Mac 编译

1. 如果使用 GitHub，选择已核对提交的源码存档；也可以使用 Code → Download ZIP。[3] 直接收到源码 ZIP 时，用可信渠道核对发送者提供的摘要。解压到新目录，不要覆盖其他版本。先阅读源码，尤其是密钥、签名、交易、网络部分和合约文件，再运行测试或构建。**不需要关闭任何系统安全保护**。
2. 从 Go 官方下载并按 macOS 说明安装与 CPU 相符的 Go 工具链。[4] `go.mod` 要求 Go 1.26.0 起。本包在 Go 1.27.1 上验证。第一次构建要联网下载依赖；不要求安装 Node 或 Solidity 编译器。
3. 在「终端」键入 `cd `（含末尾空格），把解压后有 `go.mod` 和 `README.md` 的文件夹拖进终端，回车。下面的命令只适合首次编译，输出目录已存在时会停止，**不要删除旧目录来重试**。

```bash
(
  set -eu
  umask 077
  export CGO_ENABLED=0 GOWORK=off GOTOOLCHAIN=local
  export FT_PUBLIC_READ=0 FT_TIME_READS=0
  go version
  go mod download
  go mod verify
  go test -mod=readonly -tags purego -count=1 ./...
  mkdir -m 700 "$HOME/FTDesk-RC2"
  go build -mod=readonly -tags purego -trimpath -buildvcs=false -o "$HOME/FTDesk-RC2/funtang-bot" .
)
```

**每一步都成功后再继续**。依赖校验报错、测试失败、出现安全警告时停下核查，别关掉系统或依赖校验。提示 `file exists` 说明已有输出目录，请先核实原有程序、钱包及备份。

## 不导入任何东西，先看页面

```bash
cd "$HOME/FTDesk-RC2" && ./funtang-bot -rpc http://127.0.0.1:1
```

此命令只把节点指向本机不可用的地址，不是交易禁用开关。仅用新建的空目录查看。首次应为「未导入」、链未连通，网页能看到「跑局」「设置」。这一步不需要账号。退出：确认没有任务，在启动终端按 Control+C。只关闭网页不是退出。

## 账号与启动

请先验证空库和无资产、无授权的独立测试钱包。不要使用主资产钱包；不要在共享设备或远程协助时操作。下面各步分开执行。

- 在上述输出目录下，首次运行 `./funtang-bot -import`。只在本机隐藏终端提示处输入测试钱包资料，不在网页、聊天、脚本、命令参数里放助记词或私钥。先核对第 0 个地址，再选择数量（包含主号，1 主 + 24 小号应填 25）。密码与恢复材料分开安全保管。
- 正常运行 `cd "$HOME/FTDesk-RC2" && ./funtang-bot`；默认连接公网节点并在本地浏览器打开。网页只用本地库密码解锁。先核对主号、网络与余额。不要转发带访问参数的地址或终端截图。不要让多台电脑同时操作同一钱包。
- 默认数据在输出目录的 `.data/`，不是源码目录。结束任务、核实已广播交易、锁定并退出，再离线备份完整数据目录。操作的电脑必须可信。严禁上传运行目录、钱包、`.data*`、明文导入文件、日志或备份。不要用 `go run` 管理钱包。
- 7702 是持续委托，移出名册、关闭程序或报名失败都不等于撤销。合约未独立审计、主网实付未经本次验证；情况不明不要重复提交。普通模式不需要部署战队合约。

## 可检查的构建材料

`go.mod`、`go.sum` 固定 Go 依赖与校验值。`contracts/ftteam.json` 是 Go 嵌入的 V2 合约数据，可在副本中以 `contracts/FTTeam.sol`、`contracts/build.cjs` 和 solc 0.8.30 重建对比；`ftteam-v1.json` 是旧版本识别用的参考数据，本包不含旧版 Solidity 源码。该项目不是所有合约都能从零构建的发行版。只在你确认源码、依赖和嵌入材料可信时使用。

`LICENSE-FunBot` 保留 FunBot 上游的 MIT 许可声明，仅代表适用的上游部分。第三方依赖各按原许可。未代项目所有人选择新增代码的发布许可；对外发布前请确认有权分享并说明允许用途。不要将此说明当作整个项目已经采用 MIT 许可。

## Sources

[3] https://docs.github.com/zh/repositories/working-with-files/using-files/downloading-source-code-archives
[4] https://go.dev/doc/install
