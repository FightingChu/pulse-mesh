## 赞助 / Sponsor

<a href="https://www.apophiscode.com"><img src="https://www.apophiscode.com/brand/apophiscode-logo.png" alt="ApophisCode" height="48"></a>

本项目的 AI 能力由 [ApophisCode](https://www.apophiscode.com) 种子计划赞助。ApophisCode 提供稳定的主流大模型 API 接入。

This project is sponsored by the [ApophisCode](https://www.apophiscode.com) Seed Program.

# PulseMesh - 工业巡检边缘 AI 平台

工业设备健康监测：振动 / 温度 / 电流 -> 边缘判断 -> 云端聚合 -> 手机告警。

目标架构：ESP32 节点(C++) -> Rust 网关 -> Go 云端(K8s) -> Python AI -> Flutter App。目前 C++ 为主机模拟器，Rust 自行生成遥测和波形；真实 ESP32 采样接入待完成。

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
- `tools/test_pipeline.py` 实际 Rust → Go → Python 链路、离线重放与重启恢复回归
- `docs/dev-setup.md` 工具链安装 + 中文路径坑

## 跑起来

云端：
```
cd cloud
go run ./cmd/api
curl http://127.0.0.1:8080/health
curl -X POST http://127.0.0.1:8080/api/v1/samples -H "Content-Type: application/json" -d "{\"device_id\":\"motor-01\",\"metric\":\"vibration_rms\",\"value\":4.8,\"level\":\"critical\"}"
```

AI：
```
cd ai
py app/main.py
curl http://127.0.0.1:8000/health
```

频谱诊断：
```
curl -X POST http://127.0.0.1:8000/spectrum -H "Content-Type: application/json" \
  -d '{"device_id":"motor-01","values":[1024 个采样点],"sample_rate_hz":1000,"rotation_hz":25}'
```

告警：
```
curl "http://127.0.0.1:8080/api/v1/alerts?device=motor-01"
curl -X POST http://127.0.0.1:8080/api/v1/alerts/alert-1/ack
```

云端诊断（转发 AI 并自动告警）：
```
curl -X POST http://127.0.0.1:8080/api/v1/diagnose -H "Content-Type: application/json" \
  -d '{"device_id":"motor-01","values":[1024 个采样点],"sample_rate_hz":1000,"rotation_hz":25}'
curl "http://127.0.0.1:8080/api/v1/diagnoses?device=motor-01"
```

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

本机链路（分别在独立终端启动，Python 不在 PATH 时使用实际解释器路径）：
```
cd ai; python app/main.py            # 终端 A
cd cloud; go run ./cmd/api            # 终端 B
cd edge; cargo run                   # 终端 C，输出 forwarded batch samples=... 和 diagnose sent: ...
curl "http://127.0.0.1:8080/api/v1/samples?device=motor-01"
```
停掉云端再 `cargo run`，数据落 `cache.jsonl`；云端恢复后下次启动先回放再发新数据。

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
