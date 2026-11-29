# 开发环境

本机已验证组合：Windows 11 + Go 1.27.3 + Python 3.14.7 + Rust 1.99.1 (gnu) + MinGW-w64 GCC 16.2 + CMake 4.4.4。

## 安装

```
winget install --id Rustlang.Rustup -e
winget install --id BrechtSanders.WinLibs.POSIX.UCRT -e
winget install --id Kitware.CMake -e
rustup toolchain install stable-x86_64-pc-windows-gnu --profile minimal
```

国内下载 rustup 组件建议先设镜像：

```
$env:RUSTUP_DIST_SERVER='https://mirrors.tuna.tsinghua.edu.cn/rustup'
$env:RUSTUP_UPDATE_ROOT='https://mirrors.tuna.tsinghua.edu.cn/rustup/rustup'
```

MSVC 工具链需要 Visual Studio Build Tools；本机走 GNU 路线，省两个 G 的下载。

## 中文路径的坑

MinGW 的 `cc1plus.exe`、`ld.exe` 和 Rust 链接器都不认 UTF-8 路径，`E:\项目开发\...` 会被读成乱码，
报 `No such file or directory`。两个解法，任选：

1. 建 ASCII junction，从 junction 路径构建（本机采用）：
```
New-Item -ItemType Junction -Path C:\pulse-mesh-link -Target E:\项目开发\pulse-mesh
```
2. 把仓库放到纯 ASCII 路径，比如 `C:\work\pulse-mesh`。

从 junction 构建时，Rust 产物目录建议也指到 ASCII 路径：

```
$env:CARGO_TARGET_DIR='C:\pulse-mesh-target'
```

## 命令

```
cd cloud; go test ./...
cd ai; py -m unittest discover -s tests -v
cd edge; rustup override set stable-x86_64-pc-windows-gnu; cargo test
cd firmware; cmake -S . -B build -G "MinGW Makefiles"; cmake --build build
```

firmware 构建后产物为 `build/pulse_firmware.exe`，直接跑会输出 JSON 行，第 43 行是 critical 尖峰。

## 跨语言链路回归

`tools/test_pipeline.py` 使用实际 Rust 网关、Go 云端可执行程序和 Python AI HTTP 服务，验证 `1e200` 幅值波形的离线缓存、上线重放、诊断告警、告警确认、云端重启恢复和重复事件去重。服务只绑定本机临时端口，缓存与日志使用临时目录；缺少可执行程序或链路失败会直接报错，不跳过验证。Windows 上测试强制终止自己的云端子进程后重启，覆盖同步日志恢复，不代表优雅退出或部署验证。

回归还启动监听地址不同、数据目录相同的第二个云端进程，要求它因目录锁冲突退出，并核对原进程继续就绪、三份日志字节及 API 快照不变；随后停止原进程并重启，验证进程退出后目录锁可重新获取。

离线缓存中混合含首尾及字段间制表符的旧版 JSON 样本和当前带路由记录，验证网关成功重放、云端保存原字段并生成严重告警；云端重启后的重复提交不再追加三份日志。

同一回归还直接向 Go 诊断入口发送 Nyquist 频点波形，覆盖小数采样率在 Python 两位小数报告中的向上/向下舍入和精确边界，并验证 Go 接受合法结果、重复请求复用结果且不再调用 AI。

混合普通频点与 Nyquist 分量的波形用于检查频带能量权重及告警链路：高频能量占比在阈值以下时只保存 normal 诊断，超过阈值时生成 bearing_wear 严重告警，并核对保存的诊断字段与响应一致。

先使用已安装工具构建，Go 与 Python 不在 PATH 时替换为实际绝对路径。Rust 必须从现有 ASCII junction 的 `edge` 目录构建，以使用该目录的 GNU 工具链覆盖；仅传 `--manifest-path` 不会切换当前目录的工具链。

```powershell
$repo = 'E:\项目开发\pulse-mesh'
$pipelineBuild = Join-Path $env:TEMP ('pulse-pipeline-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $pipelineBuild | Out-Null
$env:PULSE_CLOUD_EXE = Join-Path $pipelineBuild 'pulse-api.exe'
Set-Location (Join-Path $repo 'cloud')
go build -o $env:PULSE_CLOUD_EXE ./cmd/api
if ($LASTEXITCODE -ne 0) { throw 'Go API build failed' }
Set-Location 'C:\pulse-mesh-link\edge'
$env:CARGO_TARGET_DIR = 'C:\pulse-mesh-target'
$env:CARGO_NET_OFFLINE = 'true'
cargo build
if ($LASTEXITCODE -ne 0) { throw 'Rust build failed' }
$env:PULSE_EDGE_EXE = 'C:\pulse-mesh-target\debug\pulse-edge.exe'
Set-Location $repo
python -m unittest discover -s tools -p test_pipeline.py -v
if ($LASTEXITCODE -ne 0) { throw 'Pipeline regression failed' }
```

## 持久化模板分支检查

`infra/helm/pulse-mesh/tests/persistence_test.go` 使用 Go 标准模板引擎检查现有持久化开关：关闭时不创建或引用 PVC，也不设置日志目录；开启时保留对应资源。同时检查默认与自定义 targetPort 对应的监听地址、容器端口、探针和 Service 目标端口一致。测试只为未改动的 `toYaml` / `nindent` 提供简化替身，不能代替 `helm template`、`helm lint`、完整 YAML/schema 校验或集群部署验证。

```powershell
Set-Location 'E:\项目开发\pulse-mesh\infra\helm\pulse-mesh\tests'
go test -v persistence_test.go
if ($LASTEXITCODE -ne 0) { throw 'Persistence template regression failed' }
```
