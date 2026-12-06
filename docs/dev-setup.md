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

## 本机演示（PowerShell）

以下路径对应本机已安装工具，其他机器先改为实际路径；不用安装新依赖。先确认 8000、8080 端口空闲，再分别打开终端 A、B、C。AI 当前监听所有网卡的 8000 端口，演示时使用可信本机环境；Go 显式只监听回环地址。两个服务都在前台运行，按 Ctrl+C 停止，演示日志保留在 `$env:LOCALAPPDATA\PulseMesh\demo-data`，下次启动恢复；不要让第二个云端进程共用该目录。

终端 A：启动 AI，保持终端运行。

```powershell
$repo = 'E:\项目开发\pulse-mesh'
$python = 'D:\python\uv-python\cpython-3.14.7-windows-x86_64-none\python.exe'
Set-Location (Join-Path $repo 'ai')
& $python app/main.py
```

终端 B：启动有持久化的云端，保持终端运行。

```powershell
$repo = 'E:\项目开发\pulse-mesh'
$go = 'D:\go\bin\go.exe'
$env:PULSE_ADDR = '127.0.0.1:8080'
$env:PULSE_AI_URL = 'http://127.0.0.1:8000'
$env:PULSE_DATA_DIR = Join-Path $env:LOCALAPPDATA 'PulseMesh\demo-data'
Set-Location (Join-Path $repo 'cloud')
& $go run ./cmd/api
```

终端 C：检查就绪状态，提交一个严重样本及 120 Hz 波形。每次运行使用新的设备和事件标识，便于查看本次数据。

```powershell
$ErrorActionPreference = 'Stop'
$base = 'http://127.0.0.1:8080'
Invoke-RestMethod 'http://127.0.0.1:8000/health'
Invoke-RestMethod "$base/health/ready"
$event = [guid]::NewGuid().ToString('N')
$device = 'demo-' + $event
$sampleBody = @{
    event_id = "$event-sample"
    device_id = $device
    metric = 'vibration_rms'
    value = 4.8
    level = 'critical'
    temp_c = 55.0
} | ConvertTo-Json -Compress
$sample = Invoke-RestMethod "$base/api/v1/samples" -Method Post -ContentType 'application/json' -Body $sampleBody
$values = @(0..1023 | ForEach-Object { 0.6 * [Math]::Sin(2 * [Math]::PI * 120 * $_ / 1000) })
$diagnosisBody = @{
    event_id = "$event-spectrum"
    device_id = $device
    values = $values
    sample_rate_hz = 1000
    rotation_hz = 0
} | ConvertTo-Json -Depth 3 -Compress
$diagnosis = Invoke-RestMethod "$base/api/v1/diagnose" -Method Post -ContentType 'application/json' -Body $diagnosisBody
$diagnosis.diagnosis
Invoke-RestMethod "$base/api/v1/samples?device=$device"
Invoke-RestMethod "$base/api/v1/diagnoses?device=$device"
Invoke-RestMethod "$base/api/v1/alerts?device=$device"
Invoke-RestMethod "$base/api/v1/alerts/$($sample.alert.id)/ack" -Method Post
Invoke-RestMethod "$base/api/v1/alerts?device=$device&include_acked=1"
```

预期健康检查返回 `ok` / `ready`；诊断为 `bearing_wear`，主频接近 120 Hz；样本和诊断各生成一条严重告警。确认后，样本告警的 `acked` 为 `true`，诊断告警仍待处理。重发同一 `$sampleBody` 或 `$diagnosisBody` 会复用已保存事件。

如需运行 Rust 网关的默认演示，在终端 C 使用现有 ASCII junction；该模式自行生成模拟数据。接入 C++ 主机模拟器使用下方的标准输入管道，真实采样板仍待接入。

`PULSE_CLOUD_ADDR` 和 `PULSE_CACHE_PATH` 未设置时分别使用 `127.0.0.1:8080` 和当前目录下的 `cache.jsonl`；显式空字符串属于配置错误，默认模式和 `--stdin` 模式均在读取缓存或联网前以 2 退出，并指出变量名。修正配置后可继续重放原有缓存。

```powershell
Set-Location 'C:\pulse-mesh-link\edge'
$env:CARGO_TARGET_DIR = 'C:\pulse-mesh-target'
$env:CARGO_NET_OFFLINE = 'true'
$env:PULSE_CLOUD_ADDR = '127.0.0.1:8080'
$env:PULSE_CACHE_PATH = Join-Path $env:LOCALAPPDATA 'PulseMesh\demo-cache.jsonl'
New-Item -ItemType Directory -Path (Split-Path $env:PULSE_CACHE_PATH) -Force | Out-Null
& 'C:\Users\ChuSi\.cargo\bin\cargo.exe' run
if ($LASTEXITCODE -ne 0) { throw 'Rust gateway failed' }
```

要运行 C++ 到 Rust 的进程管道，先构建两端可执行程序并启动 AI 和云端，再在终端 C 执行。PowerShell 的 `$LASTEXITCODE` 只反映末端网关的退出码；需要同时核对两端退出码时，使用下方进程回归。

```powershell
$ErrorActionPreference = 'Stop'
$repo = 'E:\项目开发\pulse-mesh'
$firmware = (Resolve-Path (Join-Path $repo 'firmware\build\pulse_firmware.exe')).Path
$env:PULSE_CLOUD_ADDR = '127.0.0.1:8080'
$env:PULSE_CACHE_PATH = Join-Path $env:LOCALAPPDATA 'PulseMesh\demo-cache.jsonl'
New-Item -ItemType Directory -Path (Split-Path $env:PULSE_CACHE_PATH) -Force | Out-Null
& $firmware --gateway | & 'C:\pulse-mesh-target\debug\pulse-edge.exe' --stdin
if ($LASTEXITCODE -ne 0) { throw 'Firmware to edge pipe failed' }
```

该管道向云端发送 50 条样本和 1 条 1024 点诊断请求。全部确认后输出 `input requests: forwarded=51, cached=0`；首次转发失败时，本次剩余请求直接顺序落盘，全程断网时输出 `input requests: forwarded=0, cached=51`。下次启动先重放缓存；向 `--stdin` 提供空输入可只重放、不生成新样本。输入记录必须带换行，网关拒绝截断尾行。

标准输入读取、记录格式或缓存写入失败时，错误会包含本次输入从 1 开始的记录序号，以及此前已转发、已缓存的请求数，例如 `gateway input failed: input record 3 (forwarded=0, cached=2): ...`。计数不包含启动时重放的旧缓存，也不是批次正文中的样本数；失败后不再处理后续输入，已转发或已缓存的前缀记录保留。诊断不包含请求正文，失败记录需修正后重新提供。

空输入只重放时，缓存未清除会返回非零退出码并报告 `cache replay incomplete`，包括服务器拒收、缓存不可读或内容损坏的情况；原缓存保留。检查缓存路径本身失败时也返回非零并报告对应错误。缓存缺失、空文件已清除或全部重放完成时以 0 退出。有新输入时，成功写入离线缓存仍表示本批数据已接收，不要求云端在线。

地址解析完成后，网关为 TCP 连接尝试保留最多 5 秒，多个候选地址共用此时限。请求写完后，另有 5 秒接收完整的最终响应头，临时响应和分段响应共用读取时限。连接或响应超时后不确认旧缓存；标准输入模式将本次尚未转发的完整记录顺序缓存，之后可重试。DNS 解析仍由系统处理；连接、请求写入和响应读取分别计时，不是整个请求共用 5 秒。

对应的进程回归使用本机 HTTP 接收端覆盖正常转发、503 后只尝试一次连接并缓存其余记录、慢响应头超时、逐字节重放、无效输入和缓存写入失败。需要已构建的两个可执行文件：

```powershell
$repo = 'E:\项目开发\pulse-mesh'
$python = 'D:\python\uv-python\cpython-3.14.7-windows-x86_64-none\python.exe'
$env:PULSE_FIRMWARE_EXE = (Resolve-Path (Join-Path $repo 'firmware\build\pulse_firmware.exe')).Path
$env:PULSE_EDGE_EXE = 'C:\pulse-mesh-target\debug\pulse-edge.exe'
Set-Location $repo
& $python -m unittest discover -s tools -p test_firmware_edge.py -v
if ($LASTEXITCODE -ne 0) { throw 'Firmware edge regression failed' }
```

默认自行采样模式在云端确认接收时输出 `forwarded batch samples=...` 和 `diagnose sent: 1024 points`。停掉终端 B 的云端后再运行网关，`cached for retry: batch samples=...` 和 `cached for retry: diagnosis points=1024` 表示对应请求已写入演示缓存。重启云端后再次运行网关，先重放缓存再发送新数据。`cache replay: acknowledged requests=...` 是本次重放获确认的请求数，一批样本和一次诊断各计一个请求。如果重放中途失败，下次仍会从缓存首条重试。服务启动失败时先查看对应终端报错，不要删除原日志或缓存来绕过错误。

重放结束时，如果缓存文件仍然存在，网关会在标准错误输出 `cache replay: cache remains at <路径>`。即使本轮新采样已发送成功，也可按该路径找到旧缓存。此提示表示文件仍在磁盘上，不能据此推断还有多少请求待确认。

重放停止时还会报告读取错误，或给出缓存中从 1 开始的记录序号、本次已确认请求数和停止原因，例如 `cache replay: record 2 (acknowledged=1): unsupported route`。原因区分未知路由、正文超过 128 KiB 和请求未获确认；`request not acknowledged` 可能来自连接、超时、响应格式或服务拒收，不单独断定服务端故障。读取失败时不提供记录序号，缓存缺失不报错。提示不包含路由原文或请求正文；即使前几条已获确认，中途失败仍保留整份缓存，下次从首条重试。

全部请求获确认后，本地清理仍可能未完成。`cache changed during replay; retained` 表示复核发现缓存内容已变化，整份文件继续保留；`cannot verify acknowledged cache` 表示清理前无法重新读取，`cannot remove acknowledged cache` 则报告删除失败的系统错误。后两种情况应检查文件占用、权限或文件状态；已确认请求数仍有效，不代表缓存已经清除。解除占用或恢复文件可用状态后，下次仍从首条重放，全部确认且内容未变化时才清理。

## 跨语言链路回归

`tools/test_pipeline.py` 使用实际 C++ 主机模拟器、Rust 网关、Go 云端可执行程序和 Python AI HTTP 服务，验证 `1e200` 幅值波形的离线缓存、上线重放、诊断告警、告警确认、云端重启恢复和重复事件去重。服务只绑定本机临时端口，缓存与日志使用临时目录；缺少可执行程序或链路失败会直接报错，不跳过验证。Windows 上测试强制终止自己的云端子进程后重启，覆盖同步日志恢复，不代表优雅退出或部署验证。

C++ 模拟器通过真实操作系统管道向 Rust 输入 50 条样本和 1 条诊断请求，云端关闭时先完整缓存。恢复后使用独立数据目录验证全部入库、波形诊断和两条告警；再次重启云端并重复提交原始输入，要求 API 快照、三份日志字节和 AI 调用次数均不变。

在大幅值诊断和 C++ 模拟器两个场景中，回归还会停止云端，将三份日志复制到独立目录，调用离线巡检工作台生成全部设备和各单设备的 HTML。报表与停止前的 API 快照核对设备记录数、最近样本及诊断的数值和事件号、待确认告警、已确认告警时间，并检查原日志和副本字节不变。这一步验证报表生成及内嵌数据；浏览器交互回归见 `inspection/README.md`。

回归还启动监听地址不同、数据目录相同的第二个云端进程，要求它因目录锁冲突退出，并核对原进程继续就绪、三份日志字节及 API 快照不变；随后停止原进程并重启，验证进程退出后目录锁可重新获取。

离线缓存中混合含首尾及字段间制表符的旧版 JSON 样本和当前带路由记录，验证网关成功重放、云端保存原字段并生成严重告警；云端重启后的重复提交不再追加三份日志。

同一回归还直接向 Go 诊断入口发送 Nyquist 频点波形，覆盖小数采样率在 Python 两位小数报告中的向上/向下舍入和精确边界，并验证 Go 接受合法结果、重复请求复用结果且不再调用 AI。

混合普通频点与 Nyquist 分量的波形用于检查频带能量权重及告警链路：高频能量占比在阈值以下时只保存 normal 诊断，超过阈值时生成 bearing_wear 严重告警，并核对保存的诊断字段与响应一致。

先使用已安装工具构建，Go 与 Python 不在 PATH 时替换为实际绝对路径。Rust 必须从现有 ASCII junction 的 `edge` 目录构建，以使用该目录的 GNU 工具链覆盖；仅传 `--manifest-path` 不会切换当前目录的工具链。

```powershell
$repo = 'E:\项目开发\pulse-mesh'
$python = 'D:\python\uv-python\cpython-3.14.7-windows-x86_64-none\python.exe'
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
Set-Location 'C:\pulse-mesh-link\firmware'
cmake -S . -B build -G 'MinGW Makefiles'
if ($LASTEXITCODE -ne 0) { throw 'CMake configuration failed' }
cmake --build build --parallel
if ($LASTEXITCODE -ne 0) { throw 'Firmware build failed' }
$env:PULSE_FIRMWARE_EXE = (Resolve-Path build/pulse_firmware.exe).Path
Set-Location $repo
& $python -m unittest discover -s tools -p test_pipeline.py -v
if ($LASTEXITCODE -ne 0) { throw 'Pipeline regression failed' }
```

## 持久化模板分支检查

`infra/helm/pulse-mesh/tests/persistence_test.go` 使用 Go 标准模板引擎检查现有持久化开关：关闭时不创建或引用 PVC，也不设置日志目录；开启时保留对应资源。同时检查默认与自定义 targetPort 对应的监听地址、容器端口、探针和 Service 目标端口一致。测试只为未改动的 `toYaml` / `nindent` 提供简化替身，不能代替 `helm template`、`helm lint`、完整 YAML/schema 校验或集群部署验证。

```powershell
Set-Location 'E:\项目开发\pulse-mesh\infra\helm\pulse-mesh\tests'
go test -v persistence_test.go
if ($LASTEXITCODE -ne 0) { throw 'Persistence template regression failed' }
```
