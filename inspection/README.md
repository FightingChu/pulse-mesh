# 离线巡检工作台

在普通浏览器里选路线、填写检查结果、记录证据、查看跨路线待办并导出交班单。页面把检查卡、界面和选定的报表一起装入 HTML，现场使用无需启动服务。路线是可按厂区裁剪的通用观察清单，实际操作权限、设备限值和检修程序以现场规程为准。

从仓库根目录运行，使用已安装的 Python 3.14。输出参数须指向一个新文件。

```powershell
$python = 'D:\python\uv-python\cpython-3.14.7-windows-x86_64-none\python.exe'
& $python inspection/workbench.py --output "$env:TEMP\pulse-shift.html"
```

打开 HTML，填写班次、人员和设备范围，搜索设备或检查部位，逐项选择结果并填写现场证据。选择「需跟进」或「无法核实」的点会出现在跨路线待办中。打印按钮输出当前路线。页面内的编辑保存在当前标签页内存中，关闭前请导出 JSON 交班单。下一班在同版工作台点「载入交班单」选择该 JSON，即可恢复状态和备注。载入数据仅更新当前工作台。

点击导出只会请求浏览器下载，页面无法确认文件最终是否保存。编辑后的关闭提醒和载入其他交班单前的替换确认会继续保留；确认下载目录中的文件可用后，再离开或替换记录。取消下载或取消替换均不会清空当前记录。

## 带设备报表的交班

从停止写入的云端数据目录或一致性快照，复制 `samples.jsonl`、`diagnoses.jsonl`、`alerts.jsonl` 到单独目录。三个文件都要提供，空日志可为零字节。指定目录和准确的设备 ID，例如：

```powershell
& $python inspection/workbench.py --journals 'D:\巡检\日志副本' --device 'motor-01' --output "$env:TEMP\motor-01-shift.html"
```

省略 `--device` 时汇总整个副本。统计口径为日志中的历史行，告警按创建与确认记录还原，时间统一显示 UTC。缺失温度和缺失确认时间保留为空值。每张报表最多展示 500 行；超过上限时页面会提示，聚合计算使用完整输入。现场手填的压力、流量等观察项与日志报表分别呈现。HTML 中含所选范围的设备数据，按班组的资料权限分发。

告警确认耗时和相邻采样间隔使用原始纳秒时间计算差值，再四舍五入到毫秒；不会先将两个时间分别舍入。确认时间早于创建时间时保留负耗时，便于发现时钟或日志异常。

可导入云端保存的年份 `0000`，也可处理时区转换后落到 UTC 年份 `-0001` 或 `10000` 的边界记录；按实际年份排序和分组，并保留纳秒精度。显示转换后的 UTC 日期，源日志不变。

路线定义在 `routes/`，按稳定 ID 引用 `points/<路线>/` 下的检查卡及 `reports/` 下的只读 SQL。每张卡分别说明观察对象、留证内容和跟进行动。删除或更改卡片 ID 会影响旧交班单的载入。

```powershell
& $python -m unittest discover -s inspection/tests -v
```

已有 Node.js、Playwright 和 Chrome 的环境可运行交班单浏览器回归，无需下载浏览器。`PULSE_WORKBENCH_HTML` 指向本次由 `workbench.py` 生成的 HTML，`PULSE_CHROME_EXE` 指向已安装的 Chrome；Playwright 未在默认搜索路径时，将 `NODE_PATH` 指向已有模块目录。回归覆盖浏览器拒绝下载、取消离页、取消替换、成功导出及新标签页恢复：

```powershell
node --test inspection/tests/test_handoff.cjs
```
