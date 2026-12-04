# PulseMesh 开发交接

交接日期：2026-11-29（Asia/Shanghai）。本文件用于从当前聊天切换到新窗口继续开发；它记录工作上下文，不替代新窗口里的直接用户指令和实际仓库状态。

## 1. 接手时先看这里

- 项目目录：`E:\项目开发\pulse-mesh`；Windows / PowerShell。
- 分支：`main`；跟踪分支为 `gitee/main`，另有 `github` 远端。
- 本交接文档编写前的代码提交：`09a71043f2a0da4c5af96f1b9370c463046996e3`（`fix: clear stale mobile device filters after refresh`）。本轮已用 `git ls-remote` 确认 GitHub、Gitee 的 `main` 均指向此提交。
- 文档编写前工作区干净，没有未提交业务代码、未完成合并或待处理的 Git 失败。此前中断留下的移动端改动已经提交并同步，不要再提交同一阶段。
- 此文档会作为后续独立文档提交同步，所以接手时 `HEAD` 应比上述代码提交更新；以实际日志为准。
- 自动化 `pulsemesh`（名称“PulseMesh 持续开发与同步”）交接时为 PAUSED；2026-11-29 用户在新聊天直接授权恢复，现已核对为 **ACTIVE**，每 10 分钟接续，目标聊天为 `01a224cf-2a97-7dc3-a7d1-e12cd0839381`。旧聊天 `01a1ca00-b2b6-7283-b3e3-a7c0c0b7d923` 不再是该自动化目标。
- Flutter / Dart 未安装或未在当前 PATH 提供，用户明确要求先写代码、不安装 SDK；最新移动端控件回归尚未运行。

## 2. 用户目标与工作方式

用户希望持续开发一个囊括 C/C++、Go、Rust、Python、移动端、嵌入式及云原生的工业巡检项目。现有底层使用 C++，尚无独立 `.c` 源文件。用户多次明确授权：自行选择有证据的缺陷或现有功能的必要改进，每完成一个阶段就提交，并正常推送 GitHub 和 Gitee；不要反复询问是否继续、是否提交。

继续采用“核对状态 → 阅读调用路径 → 用回归证明问题 → 最小实现 → 相关验证 → 审查差异 → 精确暂存 → 提交 → 双端推送 → 核对远端”的节奏。不要为了持续运行而堆砌未经论证的功能、重复检查未变化的代码或重复提交。

用户的边界要求：

- 只使用已安装的工具链，不安装 SDK、包或新依赖。缺少环境的部分可写代码，但必须明确哪些未编译、未运行、未验证，不能称测试通过。
- 新依赖、未请求的公共 API / schema / 持久化格式调整，先说明并取得用户确认。
- 保留用户及远端已有改动；不删除数据、不改写历史、不强推、不擅自重置或覆盖文件。
- 不改 `AGENTS.md`、`CLAUDE.md`、代理设置、hooks、`.gitignore` 或门禁/CI 配置；不通过放宽断言、跳过测试、`--no-verify`、增加超时等方式绕过失败。
- 所有命令无人值守运行，不等待交互输入；Git 使用非交互 SSH。
- **任何 Git 步骤失败，立即停止并报告错误和当前已知状态；不要自动重试、换协议、rebase、强推或“补一个提交绕过”。等待用户直接确认恢复，定时触发不算授权。**
- 提交前检查暂存区是否为空。无变化就不调用 `git commit`，避免再次因 `nothing to commit` 停住整个工作流。
- 只提交当前阶段的明确文件；不要使用 `git add .` 把不属于本轮的改动混入。
- 提交及代码不添加模型/助手署名、机器人标记或自动协作者 trailer。
- 不写持久代理记忆；只维护用户明确请求的项目文档。
- 用中文简洁沟通，结果包含实际改动、验证证据、提交、同步结果及未验证范围。

本轮在仓库、工作区上级和常用 `.codex` / `.claude` 规则目录中未找到适用的 `rules/workflow.md`、`rules/INDEX.md`、`rules/commit-messages.md`，也未发现仓库内嵌套 AGENTS / CLAUDE 文件。新窗口仍须按实际目录重新检查；不要假造缺失规则的内容。

## 3. 项目结构与现有能力

链路：C++ 节点/主机模拟器 → Rust 边缘网关 → Go 云端 → Python 分析服务 → Flutter App。嵌入式部分尚未接真实 ESP32 采样驱动。

| 目录 | 语言/格式 | 作用 |
|---|---|---|
| `firmware/` | C++17、CMake、Python 输出测试 | RMS、Hann 窗、radix-2 FFT、故障分类、JSON 行主机模拟器 |
| `edge/` | Rust，标准库实现 | 模拟采样、批量转发、频谱请求、HTTP 确认、离线 JSONL 缓存 |
| `cloud/` | Go 1.27，标准库实现 | HTTP API、样本/诊断存储、告警、持久化、熔断、并发限制和指标 |
| `ai/` | Python 3.14，标准库实现 | z-score、频谱分析、有限并发 HTTP 服务、过载拒绝 |
| `mobile/` | Dart / Flutter、Kotlin、XML | 巡检、设备筛选、告警确认、诊断展示及 Android 入口 |
| `infra/` | YAML、Helm 模板 | Compose、Kubernetes、Helm 部署文件；未做实际部署验证 |
| `tools/` | PowerShell | 本机验证脚本，存在环境限制，见下文 |
| `docs/` | Markdown | 架构、开发环境和本交接文档 |

主要接口：`POST/GET /api/v1/samples`、`POST /api/v1/samples/batch`、`GET /api/v1/alerts`、`POST /api/v1/alerts/{id}/ack`、`POST /api/v1/diagnose`、`GET /api/v1/diagnoses`、`/metrics`、`/health/live`、`/health/ready`。Python 提供 `/assess`、`/spectrum`、`/health`、`/health/live`。

本轮 `git ls-files` 实测为 **98 个已跟踪文件（添加本交接文档之前）**：Go 46、Python 9、Rust 5、Dart 4、C++ 源文件 3 加头文件 1、Kotlin 1、PowerShell 1、Batch 1，其余为配置和文档。不要把构建目录、缓存或 `.git` 算入源码统计。

## 4. 已完成阶段，避免重复开发

以下提交均在交接前的代码历史中；完整细节可用 `git show <commit>` 查看。

| 提交 | 主要内容 |
|---|---|
| `09a7104` | 移动端刷新后清除失效设备筛选，四种控件场景已写，Flutter 未运行 |
| `3e65c80` | 已提交 HTTP 响应后发生普通 panic，先记录错误与堆栈再中止连接；主动 abort 保持静默 |
| `69e7387` | Go 客户端拒绝 AI 成功响应中的非法 UTF-8，避免替换字符后误认身份 |
| `0866d68` | 单条/批量样本及诊断入口在解码前验证 UTF-8，并保留 128 KiB 上限 |
| `0ad867b` | Python 过载连接关闭异常时仍释放线程名额与登记 |
| `0795b31` | z-score 去除历史大基线，避免同一波动因偏置而误判等级 |
| `d02a791` | Rust HTTP 原因短语按字节解析，支持合法非 UTF-8 高位字节 |
| `6fe9b59` | 超过 2 MiB 的未结束日志尾记录保留原文件并报错，不盲目截断 |
| `e22e838` | AI 响应中单项频带比例必须在 `[0, 1]`，不能借总和容差通过 |
| `73319b0` | C++ 频谱先平移基线再去均值，保留大偏置上的微小振动 |
| `ef9286b` | Python 畸形 GET 请求目标返回 JSON 400 并关闭连接 |
| `145f768` | Rust HTTP 状态原因短语拒绝非法 ASCII 控制字符，避免错误确认缓存 |
| `061c777` | Python 频谱处理大直流偏置时保持幅值、频带比例和主频 |
| `8a77dd8` | 普通合并远端 README 赞助说明，保留双方历史 |
| `f930b84` | 用 `math.hypot` 避免历史偏差平方下溢、极端尖峰评分失真 |

更早已有：样本必填数值校验、波形 null 点拒绝、可选样本字段显式 null 拒绝、显式零转频保留、非法查询编码和重复查询参数拒绝、目录独占锁、有限 JSONL 容量、AI 熔断、离线缓存同步写入和重放确认等。先搜索现有实现和回归，不要重复引入同类逻辑。

远端 README 顶部的 ApophisCode 赞助内容由用户直接在 GitHub 修改，必须保留。曾因此产生 `fetch first`；已在用户确认后普通合并解决，不是仍未解决的阻塞。

## 5. 最新移动端阶段

实现位置：`mobile/lib/main.dart` 的 `_SamplesViewState.load()`。在成功刷新后的同一个 `setState` 中赋新数据，并在选中设备不存在时将 `selectedDevice` 设为 `null`。刷新失败不清除已有数据/筛选。

`mobile/test/samples_view_test.dart` 使用现有 `http` 包的 `runWithClient` / `MockClient`，覆盖设备移除、空响应、设备保留、503 失败四种场景，不新增依赖或公开 API。该测试只是已编写并静态复核，尚未通过 Flutter 实际执行验证。`mobile/test/api_test.dart` 同样不能当作已经通过。

如果日后用户提供 Flutter 环境，再执行 `flutter test` / 分析 / 运行验证；目前不要安装 SDK，也不要通过其他语言模拟 Dart 后宣称控件回归通过。

## 6. 工具链与验证方式

下列绝对路径本轮已确认存在；工具不在 PATH 不代表未安装。进程内修改 PATH 即可，不改全局配置。

```powershell
$repo = 'E:\项目开发\pulse-mesh'
$go = 'D:\go\bin\go.exe'
$python = 'D:\python\uv-python\cpython-3.14.7-windows-x86_64-none\python.exe'
$cargo = 'C:\Users\ChuSi\.cargo\bin\cargo.exe'
$mingw = 'C:\Users\ChuSi\AppData\Local\Microsoft\WinGet\Packages\BrechtSanders.WinLibs.POSIX.UCRT_Microsoft.Winget.Source_8wekyb3d8bbwe\mingw64\bin'
$env:PATH = "D:\go\bin;C:\Users\ChuSi\.cargo\bin;$mingw;$env:PATH"
```

`cmake.exe`、`ctest.exe`、`gcc.exe`、`g++.exe` 均位于上述 MinGW 目录。`C:\pulse-mesh-link` 是指向真实仓库的现有 ASCII junction，Rust/C++ 从这里构建以避开 MinGW 中文路径问题；Rust 产物位于 `C:\pulse-mesh-target`。不要重复创建或删除这些路径。

现有证明命令以 `.github/workflows/ci.yml` 和 `firmware/README.md` 为准。下列是 PowerShell 适配；每一步非零退出后停止处理当前阶段，不忽略错误。

### Go

在 `E:\项目开发\pulse-mesh\cloud` 运行：

```powershell
Set-Location (Join-Path $repo 'cloud')
$formatted = @(gofmt -l .)
if ($LASTEXITCODE -ne 0) { throw 'gofmt failed' }
if ($formatted.Count -ne 0) { $formatted; throw 'Go formatting check failed' }
& $go vet ./...
if ($LASTEXITCODE -ne 0) { throw 'go vet failed' }
& $go test ./...
if ($LASTEXITCODE -ne 0) { throw 'go test failed' }
$env:CGO_ENABLED = '1'
$env:CC = Join-Path $mingw 'gcc.exe'
& $go test -race ./...
if ($LASTEXITCODE -ne 0) { throw 'Go race tests failed' }
& $go test ./internal/httpapi -run '^$' -fuzz '^FuzzValidateSample$' -fuzztime=10s
if ($LASTEXITCODE -ne 0) { throw 'FuzzValidateSample failed' }
& $go test ./internal/httpapi -run '^$' -fuzz '^FuzzDecodeJSON$' -fuzztime=10s
if ($LASTEXITCODE -ne 0) { throw 'FuzzDecodeJSON failed' }
& $go test ./internal/httpapi -run '^$' -fuzz '^FuzzSampleJSONRoundTrip$' -fuzztime=10s
if ($LASTEXITCODE -ne 0) { throw 'FuzzSampleJSONRoundTrip failed' }
```

另有 `FuzzDecodeDiagnosisJSON`，按变更相关性运行。不要修改 CI 来减少检查。

### Python

```powershell
Set-Location (Join-Path $repo 'ai')
$env:PYTHONPYCACHEPREFIX = Join-Path $env:TEMP 'pulse-mesh-pycache'
& $python -m compileall -q app tests
if ($LASTEXITCODE -ne 0) { throw 'Python compilation failed' }
& $python -m unittest discover -s tests -v
if ($LASTEXITCODE -ne 0) { throw 'Python tests failed' }
```

`py` launcher 当前不可用。`tools/verify.ps1` 依赖 `py`，且其检查不等于完整 CI，不要只跑它就宣称全部通过，也不要为绕过环境问题改门禁脚本。

### Rust

```powershell
Set-Location 'C:\pulse-mesh-link\edge'
$env:CARGO_TARGET_DIR = 'C:\pulse-mesh-target'
$env:CARGO_NET_OFFLINE = 'true'
& $cargo fmt --all -- --check
if ($LASTEXITCODE -ne 0) { throw 'Rust formatting failed' }
& $cargo test
if ($LASTEXITCODE -ne 0) { throw 'Rust tests failed' }
```

### C++ 固件主机测试

```powershell
Set-Location 'C:\pulse-mesh-link\firmware'
cmake -S . -B build -G 'MinGW Makefiles'
if ($LASTEXITCODE -ne 0) { throw 'CMake configuration failed' }
cmake --build build --parallel
if ($LASTEXITCODE -ne 0) { throw 'Firmware build failed' }
ctest --test-dir build --output-on-failure
if ($LASTEXITCODE -ne 0) { throw 'CTest failed' }
$env:PULSE_FIRMWARE_EXE = (Resolve-Path build/pulse_firmware.exe).Path
& $python -m unittest discover -s test -p test_output.py -v
if ($LASTEXITCODE -ne 0) { throw 'Firmware output tests failed' }
```

### 验证记录的可信范围

以下是原聊天实际执行过的历史结果，本次只写交接文档，没有重新执行这些套件；新窗口不得将它们表述为本轮重新验证通过。代码修改后须运行相关证明命令，读取输出再报告。

- Go 最近在 `3e65c80` 阶段完成格式、vet、全量、race 和三组 10 秒 fuzz，均成功。
- Python 最近在 `0ad867b` 阶段完成编译检查和 89 项 unittest，均成功。
- Rust 最近在 `d02a791` 阶段完成格式检查及 27 项单测、3 项 JSON、12 项缓存重放、2 项波形测试，均成功。
- C++ 最近在 `73319b0` 阶段完成 CMake 构建、CTest 1/1，以及 1 项模拟器 JSON 输出回归，均成功；这是主机测试，不是 ESP32 硬件验证。
- Flutter/Dart、Android 构建与运行、Docker/K8s 实际部署未验证。当前 PATH 也未提供 `flutter`、`dart`、`docker`、`py`。
- README 与架构文档中的旧测试数量、早期 MVP 计划并非当前验证依据，需按真实输出更新，不能照抄旧数字。

## 7. Git 同步与自动接续

远端：`github = git@github.com:FightingChu/pulse-mesh.git`；`gitee = git@gitee.com:cwyay/pulse-mesh.git`。两个远端都要正常推送，不改变现有 upstream。

```powershell
Set-Location $repo
$env:GIT_TERMINAL_PROMPT = '0'
$env:GIT_SSH_COMMAND = 'ssh -o BatchMode=yes -o ConnectTimeout=15'
git status --short --branch
if ($LASTEXITCODE -ne 0) { throw 'Git status failed; stop' }
git log -5 --oneline
if ($LASTEXITCODE -ne 0) { throw 'Git log failed; stop' }
```

每阶段精确暂存文件，读取 `git diff --cached --name-only` 确认非空及范围正确，再 `git diff --cached --check`、审查差异、提交。依次推送 `github main`、`gitee main`；每个 Git 命令后立即检查退出码，不把“检查暂存为空”写成会被误判故障的空提交。

推送成功后，用 `git rev-parse HEAD` 与 `git ls-remote --heads github main`、`git ls-remote --heads gitee main` 的完整哈希逐一比较，再检查工作区。输出不完整的长任务要轮询到退出；没有成功结果就不能宣称同步完成。

自动化已按用户直接授权迁移到当前聊天并恢复 ACTIVE，目标与间隔见第 1 节。后续再次换窗口时，通过应用的 automation 工具先查看 `pulsemesh`，再按用户授权更新目标聊天和状态；不要直接改 TOML，也不要新建同目录并行写入的重复自动化。

## 8. 接下来怎么继续

1. 阅读本文件和适用仓库规则，先核对工作区、暂存区、最近提交、两端远端，避免把旧阶段再提交一次。
2. 当前没有已承诺但未完成的业务功能。最新移动端阶段已同步，主要待办是未来有 Flutter 环境时执行控件/API 回归。
3. 持续开发可从现有模块选下一项有证据的问题；先搜索所有调用者，复现再修，避免只凭边界猜测增加大量代码。
4. 2026-11-29 接续阶段已核实幂等留存边界，采用修正文档、保持现有存储语义的处理：样本和诊断去重索引随记录淘汰，持久化重启也只恢复留存范围内的索引；告警事件标记独立保留。`ingest`、`diagnose`、`alerts` 已新增内存、持久化运行中、持久化重启后的边界回归，README/架构中的“永久幂等”及“重启识别所有历史事件”承诺已修正。本阶段实际执行 Go 格式检查、`go vet ./...`、`go test ./...`、`go test -race ./...` 及 CI 中三项 10 秒 HTTP fuzz，均通过；未重跑其他语言套件。此候选项无需重复开发；若以后需要样本或诊断永久去重，仍须先确定存储与容量语义。
5. 其他组件的历史修复已有大量回归，优先跑与改动相关的真实套件。只写文档时不用无意义地重跑所有语言工具链。
6. 2026-11-29 接续阶段修复 Rust 响应头字段未校验的问题：先用单测和真实 TCP 缓存回放复现畸形 `200` 头被错误确认，再在 `read_http_success` 中统一校验临时/最终响应字段名、CRLF 和字段值控制字节。合法空值、制表符及高位字节继续接受。实际通过 `cargo fmt --all -- --check` 和 `cargo test`：29 项单测、3 项 JSON、12 项 outbox、2 项波形测试；其他语言套件未重跑。此阶段无需重复开发。
7. 2026-11-29 接续阶段修复 Python 全整数输入的基线精度丢失：整数中点与平移先保持整数运算，避免单位波动因提前转 float 而变成零，影响 z-score 等级和频谱故障。已复现 `10^16` 基线将 warning 误判为 critical、将单位振动误判为 normal，并补充算法及真实 HTTP 回归，覆盖正负整数、奇数中点及平移溢出。实际通过 `python -m compileall -q app tests` 和 `python -m unittest discover -s tests -v`，93 项测试成功；其他语言与部署未重跑。此阶段无需重复开发。
8. 2026-11-29 接续阶段修复 C++ JSON 数值序列化的内部 48 字节限制：已复现调用方空间充足时 `±1e48` 与正负最大有限 double 在两个序列化入口仍失败。`JsonWriter::appendDouble` 改为写入调用方剩余缓冲区，小数格式不变；补充数值往返、精确容量、短缓冲区和数值中途截断回归，验证失败时清空输出且不越界。实际通过 CMake 构建、CTest 1/1、模拟器 JSON 输出测试 1 项；仅为主机验证，未验证 ESP32 硬件。此阶段无需重复开发。
9. 2026-11-29 接续阶段修复 Go 日志读取器的换行容量差一问题：样本、诊断、告警日志中恰好 2 MiB 的完整 JSON 可通过尾行修复，却因 Scanner 未预留换行而无法打开。三个读取器各增加一个换行字节的容量；边界回归覆盖上限前一字节、上限、超限一字节，以及有/无末尾换行、再次打开和文件字节保留。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz；其他语言及部署未重跑。此阶段无需重复开发。
10. 2026-11-29 接续阶段修复 Rust 大幅值诊断请求膨胀：合法 `1e200` 配置在边界长度标识符下生成 211021 字节请求，并被离线缓存拒绝。绝对值至少 `1e16` 的采样点改用可往返的科学计数法，其他点保持四位小数。实际通过 Rust 格式检查及 29 项单测、4 项 JSON、13 项 outbox、3 项波形回归；实际网关进程发送的 `1e200` 波形为 23253 字节，标准 JSON 解码与 Python 频谱分析成功，结果为 bearing_wear。该进程检查使用本地测试接收器，未运行完整 Go 云端链路或部署验证；其他语言全套未重跑。此阶段无需重复开发。
11. 2026-11-29 接续阶段补齐实际 Rust → Go → Python 链路回归，脚本为 `tools/test_pipeline.py`，运行方式见 `docs/dev-setup.md`。已构建实际 Go/Rust 程序并验证大幅值离线缓存、上线重放、频谱诊断、告警确认、云端终止后重启恢复、重复事件不追加记录且不再调用 AI。跨语言回归 1 项、Python AI 全量 93 项及编译检查通过；这是 Windows 本机测试，未覆盖 Flutter、ESP32、容器部署或优雅退出，未重跑 Go/Rust 单元套件。本阶段不改业务实现或门禁配置。
12. 2026-11-29 接续阶段修复 Rust 响应读取将 `Interrupted` 当作最终失败的问题：在共用 `read_http_success` 中仅对该错误继续读取，保留已有头部字节。回归在响应各字节边界注入中断，覆盖成功、临时响应、错误状态、畸形头和不完整响应；超时、WouldBlock、连接重置仍不重试。实际通过 Rust 格式检查及 31 项单测、4 项 JSON、13 项 outbox、3 项波形测试；中断使用测试读取器模拟，未验证 Linux 信号触发的真实 EINTR，其他语言与部署未重跑。此阶段无需重复开发。
13. 2026-11-29 接续阶段修复 Go JSONL 回滚在 Seek 失败后跳过 Sync 的问题：截断成功后继续同步，并通过 errors.Join 同时保留写入、偏移恢复和同步错误。故障注入回归覆盖短写、部分写入错误、回滚同步成功/失败，并核对截断字节和后续重试追加。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz；未模拟真实断电或磁盘故障，其他语言及部署未重跑。此阶段无需重复开发。
14. 2026-11-29 接续阶段补充部分持久化后的告警恢复回归 `cloud/internal/httpapi/alert_retry_test.go`：关闭告警存储模拟不可写，覆盖单条样本、批量样本和诊断先落盘后返回 503、重新打开全部存储后补齐告警、重复重试及再次重启后的去重；核对源日志字节不变、告警日志稳定和诊断只调用一次 AI。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz；本阶段不改业务实现，未模拟真实磁盘写失败，其他语言及部署未重跑。此阶段无需重复开发。
15. 2026-11-29 接续阶段修复 Go panic 恢复沿用旧正文头的问题：真实 HTTP 回归复现未提交响应的 Content-Length 导致 JSON 500 不完整、Content-Encoding 导致 gzip 解压失败。在 `withRecovery` 中只在未提交响应的恢复分支清除这两个头；覆盖长度为 0/1/128、gzip、103 临时响应、CORS 和 500 指标。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz，既有已提交响应中止回归继续通过；其他语言及部署未重跑。此阶段无需重复开发。
16. 2026-11-29 接续阶段修复样本重试内容与告警不一致：已复现同一事件将 normal 改为 critical 时为未保存的新内容制造告警，以及告警补写时将 critical 改为 normal 导致漏报。样本存储复用诊断存储的位置索引模式，并在内部批量入口的同一把锁内返回实际采用的样本快照；HTTP 共用处理函数据此评估告警，现有 Add/AddBatch 调用和 HTTP/日志格式保持兼容。回归覆盖单条/批量、同批重复、重启、告警恢复、淘汰、匿名事件、返回值隔离和并发；实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz。其他语言、完整跨语言链路及部署本轮未重跑。

17. 2026-11-29 接续阶段修复固件 JSON 数值受 LC_NUMERIC 影响的问题：已在 Windows 德语、法语区域设置下复现样本和频谱输出逗号小数、生成非法 JSON。共用 `JsonWriter::appendDouble` 改用 C++17 `std::to_chars`，保留固定小数位数、有限值检查及调用方容量约束，不修改进程区域设置。实际通过 CMake 构建、CTest 1/1 和模拟器 JSON 输出测试 1 项；既有大数和缓冲区边界回归继续通过。ESP32 工具链的浮点 to_chars 支持、其他语言及部署本轮未验证。

18. 2026-11-29 接续阶段修复 Python 过载线程启动与服务关闭的竞态：事件同步配合真实线程复现 `server_close` 等待已登记但未启动线程时抛出 RuntimeError。将登记、启动及启动失败移除登记放在同一锁内；既有名额释放和连接清理保留。实际通过 Python 编译检查和全量 94 项 unittest，包括原有启动失败与过载清理回归；其他语言、完整跨语言链路及部署本轮未重跑。

19. 2026-11-29 接续阶段补齐 Go AI 响应主频上限校验：已复现明显超过请求采样率一半的结果被存储并产生告警。共用结果校验按 Nyquist 上限拒绝非法主频，保留 Python 两位小数所需 `0.005 Hz` 舍入容差；回归覆盖零频、边界、向上/下舍入、极大有限采样率、默认采样率，以及 502/熔断/无写入。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz；Python 仅执行主频报告探针，未重跑其全套、完整跨语言链路或部署。

20. 2026-11-29 接续阶段将 Nyquist 舍入边界加入 `tools/test_pipeline.py`：使用本轮构建的 Go/Rust 程序及实际 Python AI HTTP 服务，覆盖采样率 240.009、240.011、240.03、1000 Hz，验证主频报告、幅值、故障结果、重复请求不再调用 AI 且不重复保存。原离线重放和云端重启恢复场景继续通过；实际通过跨语言回归 1 项、Python 全量 94 项及编译检查。本阶段不改业务实现，未重跑 Go/Rust 单元套件、Flutter、ESP32 或部署验证。

21. 2026-11-29 接续阶段修复 Python 普通 POST 在请求头已非法时仍发送 100 Continue 的问题：已用真实 TCP 连接复现超限、非法/重复/缺失 Content-Length 和 Transfer-Encoding 请求先收到 100 再收到错误。提取共用 POST 长度校验，在握手前直接拒绝这些请求，保留原状态码和错误文案。回归覆盖两个分析入口、不调用分析器、合法握手、零长度、128 KiB 边界和连接复用；实际通过 Python 编译检查及全量 96 项 unittest。其他语言、完整跨语言链路及部署本轮未重跑。

22. 2026-11-29 接续阶段修复样本和诊断恢复接受整行 null 的问题：已复现 null 被解码为零值并加入内存记录；改为区分 null 与对象，遇到 null 返回恢复错误。回归覆盖单独/首部/尾部异常行、周围空白、其他非对象 JSON、合法零值对象和空行，并核对以换行结束的被拒绝日志字节不变；告警存储原有拒绝行为继续通过。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz。其他语言、完整跨语言链路及部署本轮未重跑。

23. 2026-11-29 接续阶段修复日志恢复静默替换非法 UTF-8 的问题：已复现损坏设备标识被恢复为 `�`、完整但编码损坏的缺换行尾行被补换行。三个存储读取器在解码前校验 UTF-8，尾行修复对结构完整但编码损坏的记录报错并保留字节；结构残缺尾行沿用原截断规则。回归覆盖设备/事件/未知字段、非法字节序列、有无换行、重复打开、合法 Unicode 和转义，以及残缺 UTF-8 尾行恢复。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz；其他语言、完整跨语言链路及部署本轮未重跑。

24. 2026-11-29 接续阶段限制日志尾行的反向查找范围：原实现先读到上一个换行或文件开头，才检查 2 MiB 上限，异常长尾会造成无界扫描。现在定位尾行最多读取 2 MiB 加一个分隔符字节，超限直接报错；模拟 ReaderAt 回归覆盖大文件布局、小尾行、恰好上限及超限，未创建巨型文件。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz，既有真实文件恢复和字节保留回归继续通过。其他语言、完整跨语言链路及部署本轮未重跑。

25. 2026-11-29 接续阶段校准 README 与架构文档：说明 C++ 主机模拟器和 Rust 自行生成数据的实际接入状态，修正网关环境变量名、遥测条数与诊断点数的区别、启动链路与输出示例。移除旧测试数量、“一键全部检查”和已过时 MVP 计划，明确 verify.ps1 的覆盖缺口并链接 CI、固件和跨语言验证说明。已执行本地链接、过时表述、环境变量和脚本覆盖范围自检及 Git 差异检查，核对赞助部分未变；仅修改文档，未重跑业务套件或部署验证。

26. 2026-11-29 接续阶段修复尾行扫描忽略 ReadAt 短读的问题：真实临时文件缩短后，原逻辑仍返回成功尾行位置。现在先检查实际读取字节数，短读或 I/O 错误直接返回，完整读取同时返回 EOF 保持兼容。回归覆盖真实文件缩短、零字节/部分读取、无错误短读和其他读取错误；实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz。其他语言、完整跨语言链路及部署本轮未重跑。

27. 2026-11-29 接续阶段修复 Rust `read_cache` 将路径错误误报为空缓存的问题：已复现含 NUL 的非法路径经 Path::exists 被当作不存在。改为直接读取，仅对 NotFound 返回空列表，其他错误原样传递；覆盖非法路径、缺失缓存和已有空文件不被删除。实际通过 Rust 格式检查及 32 项单测、4 项 JSON、14 项 outbox、3 项波形测试。此改动不改变 flush_cache 的确认与删除规则；其他语言、完整跨语言链路及部署本轮未重跑。

28. 2026-11-29 接续阶段修复 Rust 环境变量非法 Unicode 被当作缺失的问题：已通过子进程复现非法 PULSE_CLOUD_ADDR 静默选用默认地址。from_env 区分 NotPresent 与 NotUnicode，后者返回含变量名的配置错误；隔离子进程回归覆盖全部网关配置变量、缺省值和合法 Unicode 缓存路径。实际通过 Rust 格式检查及 32 项单测、1 项环境配置、4 项 JSON、14 项 outbox、3 项波形测试。本轮在 Windows 运行，Unix 非 UTF-8 环境变量分支未验证；其他语言、完整跨语言链路及部署未重跑。

29. 2026-11-29 接续阶段收尾并发诊断回归 `cloud/internal/httpapi/diagnosis_concurrent_test.go`：控制两个同事件请求的 AI 返回顺序，分别验证首次保存 normal 或 bearing_wear 时，迟到的不同结果不覆盖诊断、不制造或遗漏告警，两个响应与日志重新打开后的结果一致。中断后核对仅有未跟踪测试文件，未重复提交旧阶段；本轮重新执行 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz，均成功（全量与 race 命中测试缓存）。本阶段只新增回归和文档；在途请求仍可能分别调用 AI，其他语言、完整跨语言链路及部署未重跑。

30. 2026-11-29 接续阶段补充 AI HTTP 正文截断回归：真实 TCP 响应携带完整合法 JSON，但 Content-Length 少收一字节或 chunked 缺少结束块时，验证云端返回 502、后续熔断返回 503、不保存诊断或告警；完整的两类响应作为正向对照。现有业务实现已正确处理，本阶段仅补测试和文档。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz；其他语言、完整跨语言链路及部署未重跑。

31. 2026-11-29 接续阶段修正移动端 release URL 异常测试的调用方式：原测试先执行 parseApiBase 再传给 throwsFormatException，异常会在匹配器接管前抛出；现改为传入闭包，拒绝 HTTP 的断言保持不变。已静态核对实现、同文件其他异常断言和差异；Flutter/Dart 命令仍不在 PATH，未安装 SDK，未运行 flutter test，不能视为移动端测试通过。本阶段不改业务实现。

32. 2026-11-29 接续阶段修复 Helm 关闭持久化后仍引用 PVC 的问题：pvc.yaml 已受 persistence.enabled 控制，但 Deployment 原先无条件设置 PULSE_DATA_DIR、挂载并引用 PVC。现让这些字段跟随同一开关，关闭时使用现有内存模式。新增 Go 标准模板分支回归，开启/关闭两分支、格式与 vet 检查通过；仅对未改动的 YAML 格式化函数使用替身。本机未找到 Helm，未运行 helm template/lint、完整 YAML/schema 或集群验证，未安装工具，未部署；其他语言业务套件未重跑。运行方式见 docs/dev-setup.md。

33. 2026-11-29 接续阶段修复 Helm targetPort 与进程监听端口不一致：原模板只修改容器、Service 和探针端口，未设置 PULSE_ADDR，云端仍默认监听 8080。现将 PULSE_ADDR 设为同一 targetPort；扩展本地 Go 模板回归覆盖 8080/9090 和持久化开启/关闭组合，格式、回归及 vet 检查通过。未运行 Helm 渲染、完整 YAML/schema 校验或集群部署，未安装工具；其他语言业务套件未重跑。

34. 2026-11-29 接续阶段修复 `/metrics` 输出前失败的请求漏计：外层原按路径跳过计数，模拟 503 和 panic 恢复 500 均未出现在后续指标中。现用响应记录器的本次计数标记避免重复，仅补记尚未计数的请求；回归验证失败计数、正常抓取只计一次，既有 OPTIONS 预检继续通过。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz；其他语言、完整跨语言链路及部署未重跑。

35. 2026-11-29 接续阶段补充持久化样本批量编码失败回归：直接调用存储层，令后续样本的 NaN 数值或超范围时间戳编码失败，验证不返回成功项、源日志和内存快照不变、不消费事件 ID、不修改调用方时间戳，也不计为磁盘写入失败；修正后同事件重试可完整保存，重新打开日志后可去重。现有业务实现无需修改；实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz。未模拟真实磁盘故障，其他语言、完整跨语言链路及部署未重跑。

36. 2026-11-29 接续阶段修复 Python/C++ 单边频谱能量权重：独立双边 DFT 复现混合波形高频占比应约 0.2058，却被报为 0.3004 并误判 bearing_wear。两端对普通正频点的能量乘二、奈奎斯特频点计一次，分母和频带同步处理，主频选择、峰值幅度、故障阈值及接口格式不变。新增独立 DFT 对照、C++ 两个入口及 Python HTTP 回归；实际通过 Python 编译和 98 项 unittest、CMake 构建、CTest 1/1、模拟器输出测试 1 项。ESP32 硬件、Go/Rust 全套、完整跨语言链路及部署本轮未重跑。

37. 2026-11-29 接续阶段补齐频带能量权重修复后的云端链路回归：在 tools/test_pipeline.py 中加入普通频点与 Nyquist 混合波形，验证高频占比在阈值两侧时分别保存 normal 诊断或生成 bearing_wear 严重告警，保存字段与响应一致。使用本轮构建的 Go/Rust 程序及实际 Python HTTP 服务，编译检查和跨语言回归 1 项通过，既有离线重放与重启恢复场景继续通过。本阶段仅改测试和文档；未重跑各语言单元套件、ESP32 硬件或部署验证。

38. 2026-11-29 接续阶段修复 Python 路由丢弃分号后缀的问题：真实 HTTP 回归复现 `/health;`、`/health/live;probe=1`、`/assess;`、`/spectrum;version=2` 等未注册路径错误返回 200。GET/POST 改用 `urlsplit` 保留完整路径，返回 JSON 404 且不调用分析器；回归覆盖路径形式、绝对 URL、裸分号、带查询的路径后缀，以及合法路径、查询内分号和连接复用。实际通过 Python 编译检查和全量 100 项 unittest，既有畸形 IPv6 请求目标回归继续通过。其他语言、完整跨语言链路及部署本轮未重跑。

39. 2026-11-29 接续阶段补充告警批量编码失败回归：直接调用持久化告警引擎，同批先准备窗口去重标记和新告警，再让末项 NaN 或正负无穷导致编码失败，验证不返回成功项、日志和内存告警不变、不计为磁盘写入失败。修正末项并改变首项等级以绕过旧时间窗口后，全部事件可重试、告警编号连续，重启恢复后重复请求不再追加日志。现有业务实现无需修改；实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz。未模拟真实磁盘故障，其他语言、完整跨语言链路及部署本轮未重跑。

40. 2026-11-29 接续阶段补齐云端跨进程目录锁回归：在实际链路保存并确认告警后，启动不同监听地址、相同数据目录的第二个 Go 云端进程，验证它因目录锁冲突非零退出，原进程继续就绪，三份 JSONL 日志字节及 API 快照均不变。随后终止原进程并重新启动，既有恢复和去重断言验证锁释放后可接续。使用本轮构建的 Go/Rust 程序及实际 Python HTTP 服务，脚本编译检查和跨语言回归 1 项通过。本阶段仅改测试和文档；验证在 Windows 完成，未重跑语言单元套件、Unix 文件锁、优雅退出或部署验证。

41. 2026-11-29 接续阶段修复 Python 混合整数与整数值浮点数的基线精度丢失：Decimal 独立计算及真实 HTTP 回归复现 `10^18` 基线的 z≈9.192 被报为 0/normal，单位振动也被误判为平坦信号。两种算法在输入包含整数、其余浮点值均无小数部分时，先按实际值精确转为整数再复用已有去基线路径；原始输入与 `last` 类型保留。回归覆盖正负基线、极大整数、浮点值进入服务前已有舍入、当前值为浮点、奇数中点及含小数的正向对照。实际通过 Python 编译检查与全量 105 项 unittest。纯浮点及含小数部分的混合数组沿用原处理；其他语言、完整跨语言链路及部署本轮未重跑。

42. 2026-11-29 接续阶段修复 Rust 旧版缓存含制表符时无法重放：真实 TCP 回归复现无路由前缀的合法 JSON 对象被误拆为未知路由、未发起连接。重放先识别旧版 JSON 对象，再解析带前缀记录，正文原样发送；回归覆盖首部、字段间、尾部制表符，旧版及带路由格式，成功确认、503 保留全部字节，以及未知路由拒绝连接。实际通过 Rust 格式检查和 cargo test：32 项单测、1 项环境配置、4 项 JSON、16 项 outbox、3 项波形回归。缓存写入格式未变，未安装依赖；其他语言、完整跨语言链路及部署本轮未重跑。

43. 2026-11-29 接续阶段补齐旧版缓存重放的实际云端链路：在 tools/test_pipeline.py 中将含首尾和字段间制表符的旧版 JSON 样本置于当前带路由记录之前，验证 Rust 重放全部记录、Go 保留样本字段并生成严重告警；云端重启后重复提交不改变 API 快照和三份日志字节。使用本轮构建的 Go/Rust 程序及实际 Python HTTP 服务，脚本编译检查和跨语言回归 1 项通过，原有目录锁与频谱判据场景继续通过。本阶段仅改测试和文档；未重跑各语言单元套件、ESP32、Flutter 或部署验证。

44. 2026-11-29 接续阶段补齐源日志容量上限的写 API 回归：仅将测试临时样本或诊断文件扩至 256 MiB，覆盖单条样本、批量样本和诊断连续请求返回 507，核对完整文件摘要、内存快照和告警保持不变，容量拒绝不计为磁盘写失败。移除测试扩展后同一事件可成功重试，后续重复请求不增加记录或再次调用 AI。现有业务实现无需修改；实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz。本测试模拟日志容量达到上限，不代表真实磁盘耗尽或合法满日志重启；其他语言、跨语言链路及部署本轮未重跑。

45. 2026-12-01 接续阶段扩展部分持久化后的告警重试回归：复用 alert_retry_test.go 的单条样本、批量样本和诊断场景，将空的测试告警日志扩至 256 MiB，验证源记录落盘后告警写入返回 507，重复请求不改源日志、不再次调用 AI，告警文件摘要及内存状态不变且不增加磁盘写失败计数。移除测试填充后保留同一告警引擎重试，验证补齐告警和去重状态，再重新打开全部日志核对恢复；原有关闭存储的 503 场景继续保留。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz。本阶段仅改测试和交接记录；模拟容量限制，不代表真实磁盘耗尽或合法满日志重启，其他语言与跨语言链路未重跑。GitHub SSH 重置后已获用户直接授权恢复，双端核对成功，pulsemesh 自动化核实为 ACTIVE、每 10 分钟接续当前聊天。

46. 2026-12-01 接续阶段修复日志尾行恢复对空白校验不一致的问题：真实临时日志复现完整 JSON 外的垂直制表符、换页符、不换行空格或 em space 被 TrimSpace 忽略，恢复先补换行、加载随后报错，失败时仍改变原文件。共用 repairTailRecord 在补换行前校验原始 JSON，非法首尾空白直接报错并保留字节；不把这类完整记录截断。回归覆盖三类存储、首尾位置、重复打开，合法回车/空格/制表符及字符串内部 Unicode 空白继续恢复。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz。其他语言、跨语言链路及部署本轮未重跑；残缺尾行既有恢复规则未改。

47. 2026-12-01 接续阶段修复 panic 恢复沿用 Transfer-Encoding 的问题：真实 HTTP 客户端及现有恢复链路回归复现遗留 gzip 传输编码与 Go 自动追加的 chunked 组合令客户端拒绝响应，无法读取 JSON 500。withRecovery 在未提交最终响应时一并清除 Transfer-Encoding，由 net/http 重新生成正文分帧；扩展现有回归覆盖 gzip、chunked、identity 和 103 临时响应，原 Content-Length/Content-Encoding、CORS、指标及已提交响应中止检查继续保留。实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz。此触发由测试处理器注入，现有业务处理器未主动设置该头；其他语言、跨语言链路及部署本轮未重跑。

48. 2026-12-01 接续阶段补齐告警确认的容量失败回归：将测试告警日志扩至上限，通过 HTTP handler 验证确认连续返回 507 时告警仍在待处理列表、Acked/AckedAt 不变，容量拒绝不增加磁盘写失败计数。移除测试填充后在同一引擎重试，只追加一条确认记录；重复确认和重新打开日志后均保留同一确认时间、隐藏已确认项且日志字节不变。现有业务实现无需修改；实际通过 Go 格式、vet、全量、race 与 CI 三项 10 秒 fuzz。本测试模拟容量限制，未验证真实磁盘耗尽、Flutter 页面或完整跨语言链路。GitHub 超时后本次按用户直接授权重试成功，双端核对通过，pulsemesh 已通过应用工具恢复 ACTIVE、每 10 分钟接续当前聊天。

49. 2026-12-01 接续阶段修正本机演示说明：README 原有 py 启动器在本机不可用，频谱请求含“1024 个采样点”占位文本且混用 shell 语法，无法直接执行。现集中到 dev-setup.md 的 PowerShell 演示，提供已安装 Python/Go/Cargo 的路径、独立终端启动、演示数据目录、实际 1024 点波形、查询及按响应 ID 确认告警，保留 README 赞助内容。已从文档抽取请求及 Rust 命令块，在临时数据/缓存目录实际运行并核对入库、bearing_wear、两条严重告警、确认状态与重复提交日志摘要；AI 按文档入口启动，云端使用本轮构建的可执行程序。实际 Rust→Go→Python 链路回归 1 项通过，覆盖离线重放和重启恢复；验证后服务已停止。本阶段只改文档，未运行各语言全量单测、Flutter、硬件或部署验证。pulsemesh 已按用户继续任务的指令恢复 ACTIVE、每 10 分钟接续当前聊天。

50. 2026-12-01 接续阶段修复 Rust 缓存重放预先收集全部行导致的额外内存膨胀：分配器回归复现 1 MiB 短行缓存在首条未知路由被拒绝前产生 16777216 字节单次分配。flush_cache 改为直接迭代快照中的行，失败立即返回，全部确认后仍按原快照核对再删除；同一输入最大单次分配降为 2097152 字节。该测量不是进程峰值内存，仍需完整缓存快照。实际通过 Rust 格式检查与 cargo test：32 项单测、1 项环境配置、4 项 JSON、16 项 outbox、1 项内存回归、3 项波形测试；本轮构建 Go/Rust 并通过实际跨语言链路 1 项。未安装依赖，未改缓存格式；未重跑其他语言单元套件、Flutter、硬件或部署验证。

51. 2026-12-02 修正 Rust 网关的缓存提示。用本机 HTTP 接收端返回 503，复现网关已缓存含 3 个样本的批次及 1024 点诊断请求，却只提示诊断失败，恢复后又将这两个请求报告为两个样本。网关现在在缓存成功后报告批次样本数和诊断点数，重放时报告本次获得确认的请求数。已在相同的 503→201 场景核对实际输出与缓存内容，Rust 格式检查、全套测试及 Rust→Go→Python 链路回归通过。演示文档已更新。本轮在 Windows 本机验证，未运行 Flutter、硬件或部署测试。

52. 2026-12-02 修正网关对遗留缓存的漏报。实测旧样本被拒收、新批次及诊断发送成功时，原网关只输出新请求的成功信息。现在网关在重放结束、发送新请求前检查缓存路径，向标准错误报告仍存在的缓存文件。Rust 格式检查及全套测试通过；Windows 本机 Rust→Go→Python 回归在旧版本因缺少该提示失败，修复后通过，并核对旧缓存字节保留、首次启动及成功清空时的输出。未验证 Flutter、硬件或部署环境。

53. 2026-12-02 修正 Go 模拟器在最后一次发送后仍等待采样间隔的问题。将等待移到第二次及后续采样开始前。本机 HTTP 接收端使用 `-ticks 1 -interval 1s` 实测，样本送达到进程退出从 1.008 秒降至 0.003 秒。发送三条时，两次间隔均为 1.002 秒，零条时接收端收到零个请求。Go 格式检查、vet、全量测试、race 和 CI 三项 10 秒 fuzz 均通过。本轮针对模拟器验证，使用 Windows 本机接收端。

54. 2026-12-02 修正 Go 模拟器处理 `-url` 末尾斜杠的方式。使用本机模拟器和云端复现：带 `/` 的地址使每条样本先 POST 到 `//api/v1/samples`，收到 307 后才向正确路径重新发送。现在模拟器在采样循环前拼好样本地址。对照实测带和不带末尾 `/` 的地址各直接 POST 一次，均返回 201 并各入库一条样本。Go 格式检查、vet、全量测试、race 和 CI 三项 10 秒 fuzz 均通过。本轮验证范围为 Windows 本机 Go 模拟器和云端。

55. 2026-12-02 修复 Rust 网关和 C++ 主机合成器在奈奎斯特频点误报轴承磨损的问题。240 Hz 采样、零转频时，零初相的 120 Hz 正弦应当全零。旧 C++ 实现以 0.6 幅值即可复现误报，旧 Rust 网关以 1e12 幅值把放大的浮点残差送入诊断。两端现在对每步恰为半周期或整周期的合成分量使用零值。Windows 实际 Rust→Go→Python 链路在这两个幅值下均保存 normal 诊断，诊断告警为零。采样率 240.01 Hz、幅值 1 的对照仍检出 120 Hz 并生成一条诊断告警。Rust 格式与全套测试、C++ 主机构建与 CTest、模拟器输出测试及既有跨语言链路回归通过。ESP32 真机验证仍待进行。

56. 2026-12-02 修正 C++ 主机模拟器在标准输出写入失败时的退出码。Windows 本机用真实子进程复现了读端已关闭、模拟器仍以 0 退出的问题。现在逐行检查遥测和频谱摘要的写入结果，并在报告成功前检查最后一次缓冲区刷新。相同断管场景下退出码为 1，正常接收时输出 51 条可解析 JSON 并以 0 退出。主机 CTest 1/1 及两项进程级输出测试通过。验证范围为 Windows 主机模拟器。

57. 2026-12-03 离线巡检工作台达到 500 个有效项目文件后，继续验收合法大数值日志。两条最大有限浮点数会使 SQLite AVG 累加溢出为 inf，工作台命令因 JSON 拒绝非有限数值而退出。现使用标准库 Fraction 在内存报表连接中精确累加，求平均值后转回浮点数。原失败日志已成功生成含 19 份报表、60 条路线及 302 张检查卡的页面。工作台 6 项回归全部通过，新增回归覆盖正负大数、异号抵消、极小数、零值、普通值、设备筛选和完整 HTML 生成。本阶段修改位于 inspection/journal.py、inspection/reports/metric-range.sql 和 inspection/tests/test_workbench.py。工作台及固件断管修复仍为未提交改动。当前自动化 pulsemesh 每 5 分钟接续当前聊天 01a23631-7231-75a1-b5e2-e193bf9001e2，优先收尾已有工作。

58. 2026-12-03 修正离线报表的纳秒时间排序。原时间转换使用 Python datetime 并截断为微秒，较新记录先写入、较旧记录后写入且两者相差 800 纳秒时，最近读数报表错误地选中较旧记录。共用时间转换现保留原始纳秒尾数，统一输出九位小数的 UTC 时间。原日志通过工作台命令重新生成全部 19 份报表，最近事件正确返回 newer。工作台 7 项回归全部通过，覆盖最近采样、最近诊断、日志覆盖范围、告警确认时间、正负时区偏移以及整数秒和微秒旧记录。本阶段修改 inspection/journal.py 和 inspection/tests/test_workbench.py，仍待提交。

59. 2026-12-03 收尾审查了固件断管修复和离线巡检工作台。工作台包含 60 条路线、302 张检查卡、19 份报表及使用说明，项目实测 500 个有效文件。Windows C++ 主机构建、CTest 1/1、两项进程输出回归及工作台 7 项回归通过。既有浏览器验收覆盖离线搜索、跨路线记录、JSON 导出与新标签页恢复、打印预览；本机 Go 日志验收覆盖设备筛选和告警确认重放。提交前本地、GitHub 和 Gitee 均为 72a0efdb0d7f7b9aa49794aac0e442c349914d9b，暂存区为空。固件修复与巡检工作台按两个独立提交收尾，实际同步结果以 Git 日志和远端核对为准。ESP32、Flutter 和部署环境仍未验证。

60. 2026-12-04 接通 C++ 主机模拟器与 Rust 网关的标准输入管道。`pulse_firmware --gateway` 输出 50 条 `/api/v1/samples` 和 1 条 `/api/v1/diagnose` 的路由请求行，`pulse-edge --stdin` 保留正文和事件 ID，转发失败后将本次剩余输入顺序写入已有缓存。原逐条重连方案在断网 20 秒后只缓存 9 条；修正后相同场景 2.448 秒内缓存全部 51 条，字节核对一致。实际 C++→Rust→Go→Python 回归验证恢复后保存 50 条样本、1 条诊断和 2 条告警；云端再次重启后，重发原始输入不改三份日志或 API 快照，也不重复调用 AI。Rust 格式与全套 61 项测试、C++ 构建、CTest 1/1、固件进程 4/4、管道进程 4/4、实际跨语言回归 1/1 通过。默认演示模式保留，HTTP API、缓存格式和依赖未变；ESP32、Flutter、Docker/K8s 部署仍未验证。提交及同步状态以实际 Git 核对为准。

61. 2026-12-04 修正 Rust 网关空输入只重放时的退出状态。用实际进程复现服务器返回 503、缓存仍在却以 0 退出；缓存路径为目录、非法 UTF-8 和未知路由也被误报成功。现在 `--stdin` 未接收新记录且重放后缓存仍存在时返回非零并报告 `cache replay incomplete`，保留原文件；检查路径失败同样向上传递错误。已验证恢复接收后正常重放清除、缓存缺失及空文件成功退出，有新输入的离线缓存行为保持不变。Rust 格式与全套测试、7 项管道进程回归、实际 C++→Rust→Go→Python 链路 1 项通过；实际 Go 拒收旧记录时也非零退出并保留原字节。输入中途截断的调查确认现有实现会非零退出且保留此前完整记录，无需修改。本阶段未重跑 Go/Python 全量单测或 C++ 单元套件；ESP32、Flutter 和部署仍未验证。提交及同步以实际 Git 核对为准。

62. 2026-12-04 修复离线巡检的告警确认耗时和相邻采样间隔精度。实际 Go 日志中 16 条确认记录有 8 条因 SQLite JULIANDAY 分别舍入两个时间而出现 1 毫秒偏差，固定日志还复现了耗时排名颠倒。共用 elapsed_seconds 先按已归一化 UTC 时间计算整数纳秒差，再四舍五入到毫秒，两份 SQL 报表复用该函数。工作台全套 8/8 通过，覆盖正负耗时、半毫秒边界、跨日、跨时区、整数秒、缺失确认时间、设备筛选、排序及 HTML 数据；重新生成的 16 条真实 Go 确认日志全部与独立 Decimal 计算一致，实际采样间隔与 HTML 中 up=0.015 秒、down=0.014 秒且排名正确，三份源日志摘要不变。未修改接口、持久化格式或依赖；本阶段未重跑其他语言单元套件、浏览器操作或部署测试。旧缓存被拒收时继续发送本轮新数据已有明确回归，本阶段不改该约定。

63. 2026-12-04 修复工作台导入合法 Go 年份边界日志失败的问题。原实现拒绝年 0，且年 1 / 9999 的合法时区偏移在转 UTC 后可能超出 Python datetime 范围。共用解析将日期映射到等价的 400 年公历周期内，完成校验和时区换算后恢复实际年份；耗时按周期天数还原，保留纳秒。内存报表连接按数值年份比较时间，三份按日 SQL 取完整日期，最新温度记录的 CASE 聚合同样使用时间排序，避免 UTC 年 -0001 / 10000 的排序和分组错误。云端接口、JSONL 文件和依赖未变。工作台 10/10 回归通过；独立 Go 参考核对 348 个时间转换、排序和 348 组耗时全部一致；真实 Go 服务写入 6 个边界样本后可导入并生成全部 19 份报表，三份源日志摘要不变。覆盖年 0 闰日、跨年偏移、正负耗时、非法日期、缺时区及 24 点拒绝；本阶段未重跑其他语言全量单测、浏览器操作、硬件或部署验证。

64. 2026-12-04 完成 CRLF 长记录边界调查，确认没有 Go 与工作台的导入兼容性差异。使用本轮构建的实际 Go API 和工作台 load_copy，对样本、诊断、告警三类日志分别测试 2097151 / 2097152 / 2097153 字节 JSON 正文加 LF / CRLF，共 18 个场景，双方接受与拒绝结果全部一致，源文件摘要均未改变。当前上限按 LF 前的完整记录计数，CR 计入记录长度：2097151 字节正文加 CRLF 可读，2097152 字节正文加 LF 可读，同样正文加 CRLF 则双方均拒绝。保持现有上限、尾行恢复和读取实现，不增加回归或放宽检查。第 62 阶段留下的 CRLF 兼容性疑点已关闭；年份边界问题已在第 63 阶段修复。

65. 2026-12-04 修复交班单下载取消后丢失未保存保护的问题。真实 Chrome 断网页面中，将当前浏览器上下文的下载设置为拒绝，复现 download.failure=canceled 后 dirty 被清除，离页不再拦截，载入旧交班单无需确认便覆盖班次和现场备注。导出现在只请求下载，保留编辑保护；载入确认文案改为先确认交班单已保存，避免误称当前内容一定未导出。新增 inspection/tests/test_handoff.cjs，使用已有 Node、Playwright 和 Chrome，原代码因缺少保护失败，修复后 1/1 通过，覆盖下载拒绝、真实 beforeunload 对话框取消、载入替换取消、成功导出 JSON、新标签页恢复及确认替换。Python 工作台全套 10/10 与 JavaScript 语法检查通过，浏览器页面错误为零。JSON 交班格式未变，未安装依赖；成功请求下载后也继续保留离页提醒，因为页面无法确认浏览器最终保存结果。其他语言套件、硬件及部署本阶段未验证。

## 9. 可粘贴到新窗口的开场指令

> 请阅读 `E:\项目开发\pulse-mesh\docs\HANDOFF.md`，接手 PulseMesh 工业巡检项目。继续按文档中的既有授权与约束开发：每个阶段精确提交并正常同步 GitHub/Gitee，只使用已安装工具，不安装 Flutter/Android/Docker 等环境；缺环境的代码明确标记未验证。先检查实际仓库和远端状态，保留我的远端 README 赞助说明及其他改动，不重复提交已完成阶段。先核对 pulsemesh 自动化的实际状态和目标聊天，避免两个窗口并行修改仓库。任何 Git 步骤失败立即报告，不能自动重试或强推。
