#!/bin/zsh -f
set -eu
umask 077
cd -P -- "${0:A:h}"
export PATH="/usr/bin:/bin:/usr/sbin:/sbin:/usr/local/go/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
fail() { print -u2 -r -- "编译停止：$1"; exit 1; }
[[ -f go.mod && -f main.go && -d public && -d contracts ]] || fail '请完整解压 FTDesk 源码。'
[[ ! -e .data && ! -L .data ]] || fail '这里已有运行数据，请另行解压到空文件夹，勿删除原数据。'
command -v go >/dev/null || fail '请先安装 Go 1.27.5 或满足 go.mod 的新版 Go，再重新打开终端。'
out="$PWD/FTDesk"
check_target() {
  [[ ! -L "$out" && ( ! -e "$out" || -f "$out" ) ]] || fail 'FTDesk 不是普通文件，未覆盖。'
}
check_target
export CGO_ENABLED=0 GOWORK=off GOENV=off GOTOOLCHAIN=auto GOFLAGS=-mod=readonly
export FT_PUBLIC_READ=0 FT_TIME_READS=0 FT_PUBLIC_SIM=0 FT_UI_TEST=0
unset GOOS GOARCH GOROOT FT_TEST_RESERVED_ADDR FT_TEST_RESERVED_ROOT
print -r -- "FTDesk RC3.1 · 仅编译，不启动、不导入。输出位置：$out"
print -r -- '[1/3] 检查 Go 和依赖；首次可能联网下载工具链和依赖。'
go version
go mod download
go mod verify
print -r -- '[2/3] 运行本地测试…'
go test -mod=readonly -tags purego -count=1 ./...
print -r -- '[3/3] 编译本机程序…'
stage=$(/usr/bin/mktemp -d "$PWD/.ftdesk-build.XXXXXXXX")
cleanup() { /bin/rm -f -- "$stage/FTDesk"; /bin/rmdir -- "$stage"; }
trap cleanup EXIT
go build -mod=readonly -tags purego -trimpath -buildvcs=false -o "$stage/FTDesk" .
/bin/chmod 700 "$stage/FTDesk"
check_target
if [[ -e "$out" ]]; then
  /usr/bin/cmp -s "$stage/FTDesk" "$out" || fail '这里已有不同的 FTDesk，未覆盖。请在新解压目录编译。'
  [[ -x "$out" ]] || fail '已有文件没有执行权限，未改动。请在新解压目录编译。'
  print -r -- '文件完全相同，已保留原文件。'
else
  /bin/ln -h "$stage/FTDesk" "$out" || fail '无法安全放置程序，请检查本地文件系统和输出位置。'
  [[ -f "$out" && ! -L "$out" && "$out" -ef "$stage/FTDesk" ]] || fail '输出位置已变化，请核实。'
fi
print -r -- "编译完成：$out"
print -r -- '只复制 FTDesk 到新建的账号组文件夹，先按 README 离线检查。请勿转发用过的目录。'
if [[ ${FTDESK_REVEAL:-1} != 0 ]]; then
  /usr/bin/open -R "$out" || print -r -- '请在访达手动查看上方路径。'
fi
