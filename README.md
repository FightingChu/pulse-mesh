## 赞助 / Sponsor

<a href="https://www.apophiscode.com"><img src="https://www.apophiscode.com/brand/apophiscode-logo.png" alt="ApophisCode" height="48"></a>

本项目的 AI 能力由 [ApophisCode](https://www.apophiscode.com) 种子计划赞助。ApophisCode 提供稳定的主流大模型 API 接入。

This project is sponsored by the [ApophisCode](https://www.apophiscode.com) Seed Program.

# PulseMesh - 工业巡检边缘 AI 平台

工业设备健康监测：振动 / 温度 / 电流 -> 边缘判断 -> 云端聚合 -> 手机告警。

目标架构：ESP32 节点(C++) -> Rust 网关 -> Go 云端(K8s) -> Python AI -> Flutter App。目前 C++ 主机模拟器可通过标准输入管道接入 Rust 网关；Rust 也保留自行生成遥测和波形的默认模式，真实 ESP32 采样接入待完成。

仓库：[GitHub](https://github.com/FightingChu/pulse-mesh) | [Gitee](https://gitee.com/cwyay/pulse-mesh)

## 目录

- `firmware/` C++17，RMS 计算 + 三级判级，输出 JSON 行
- `edge/` Rust std-only，转发云端，断网落 `cache.jsonl`
- `cloud/` Go 1.27 stdlib-only，`/health`、`POST/GET /api/v1/samples`
- `cloud/internal/alerts` 告警引擎，5 分钟去重 + 确认接口
- `GET /metrics` Prometheus 计数器，请求日志 + CORS + 优雅关闭
- API 限制 128 KiB 请求体；网关 outbox 有容量上限、同步写盘和 2xx 确认重放
- 网关事件带 `event_id`；云端样本和诊断在记录留存范围内去重，告警事件索引独立保留；持久化重启后恢复相同去重范围，详见 `docs/architecture.md`
- 网关按批发送遥测（`POST /api/v1/samples/batch`），减少连接与落盘同步次数
- 样本和诊断列表支持有界 `limit=1..100` 查询
- 云端每批样本一次 JSONL append/fsync，整批落盘成功后才确认
- 网关设备 ID、遥测条数、间隔、采样率与转频分别通过 `PULSE_EDGE_DEVICE_ID`、`PULSE_SAMPLE_COUNT`、`PULSE_SAMPLE_INTERVAL_MS`、`PULSE_SAMPLE_RATE_HZ`、`PULSE_ROTATION_HZ` 配置并校验
- 设置 `PULSE_DATA_DIR` 开启 JSONL 持久化；Compose/Helm 已挂载 `pulse-data` 卷
- AI 熔断冷却保护；云端最多并发处理 4 个诊断请求
- AI HTTP 并发 worker 有上限，过载明确返回 503 并提示重试
- JSONL 后端自动修复断电尾行；Kubernetes 持久化配置按单副本部署
- 持久化目录带操作系统独占锁，阻止第二个写实例
- `/health/live` 和 `/health/ready` 分离进程存活与存储可用状态
- 持久化日志单文件 256 MiB 上限；Prometheus 监控记录数、日志大小和写失败数
- `ai/` Python 3.14 stdlib-only，z-score 异常检测 + FFT 频谱故障分类
- `mobile/` Flutter，巡检样本、告警确认、频谱诊断历史、下拉刷新与离线状态
- `mobile/android/` Android INTERNET 权限与网络安全配置；debug 仅允许模拟器访问 `10.0.2.2` 明文 HTTP，release 默认要求 HTTPS
- `infra/` docker-compose + K8s Deployment
- `tools/verify.ps1` 本机基础检查脚本；完整检查范围见下方说明
- `tools/test_pipeline.py` 实际 C++ → Rust → Go → Python 链路、离线重放与重启恢复回归
- `tools/test_firmware_edge.py` 固件管道转发、输入边界和缓存失败回归
- `docs/dev-setup.md` 工具链安装 + 中文路径坑

## 跑起来

现场巡检可使用[离线巡检工作台](inspection/README.md)。按设备选择路线、填写检查结果、导出交班单；提供云端日志副本后可查看设备报表。生成的 HTML 可在浏览器中离线打开。

Windows 本机演示见 [开发环境：本机演示](docs/dev-setup.md#本机演示powershell)。按独立终端启动 Python AI 和 Go 云端，再运行完整的 PowerShell 请求示例：生成 1024 个真实数值采样点、提交样本与诊断、查询记录并按返回 ID 确认告警。无需硬件或 Flutter，数据保存在独立的本机演示目录。

该说明提供本机已安装工具的绝对路径，避开不可用的 `py` launcher 和未加入 PATH 的 Cargo；其他机器按实际安装位置修改路径。Rust 网关的启动与离线重放步骤也在同一节。

本机基础检查（依赖 `py` launcher）：
```
pwsh tools/verify.ps1
```

该脚本不覆盖全部 CI 检查，且缺少 Rust/C++ 工具链时会跳过对应部分。完整命令以 [CI 配置](.github/workflows/ci.yml) 为准；固件输出测试见 [firmware/README.md](firmware/README.md)，跨语言回归见 [开发环境](docs/dev-setup.md#跨语言链路回归)。本机 `py` 不可用时，按 [HANDOFF.md](docs/HANDOFF.md) 中的绝对解释器路径运行 Python 检查。

没有硬件时造数据：
```
cd cloud
go run ./cmd/simulator -ticks 30 -interval 500ms
```

## 判据

历史窗口不含当前值，至少 3 点，标准差下限 `1e-6`。
`|z| >= 6` critical，`|z| >= 3` warning，其余 normal。

频谱按主频与转频比值和频带能量分类；峰值幅度按对称 Hann 窗的系数和归一化，奈奎斯特频点不加倍。

## 验证状态

- 分阶段验证记录、执行命令及未验证范围见 [HANDOFF.md](docs/HANDOFF.md)。不同阶段运行的套件不同，历史测试数量不代表当前提交全量通过。
- 待验证：Flutter 控件/API、Android 构建与运行、真实 ESP32 采样与工具链、Docker / K8s 部署。

工具链安装见 `docs/dev-setup.md`。中文路径会让 MinGW / Rust 链接器读不到文件，用 ASCII junction 构建。

Flutter 补齐后：
```
cd mobile
flutter pub get
flutter run --dart-define=PULSE_API=http://10.0.2.2:8080
```
真机调试时将 `PULSE_API` 指向电脑局域网地址并使用 HTTPS；release 构建传入 `--dart-define=PULSE_API=https://api.example.com`，代码会拒绝 HTTP。
