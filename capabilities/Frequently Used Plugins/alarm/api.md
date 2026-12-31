# alarm API 与配置

## 端点（本地、无鉴权）

| 方法 | 路径 | 用途 |
|---|---|---|
| GET | `/` | 存活探测：`{"ok":true,"time":...,"alarms":N,"active":M}` |
| POST | `/alarms` | 创建 |
| GET | `/alarms` | 列表（按 next 排序） |
| PUT | `/alarms/{id}` | 改时间/铃声（全量替换，必须带 `at`，缺则 400） |
| DELETE | `/alarms/{id}` | 取消 |
| POST | `/alarms/{id}/snooze` | `{"minutes":1..120}` |
| POST | `/alarms/{id}/skip` | 跳过下一次触发（每日/周→下个周期，once→done）；正在响时只静音、不推进 |
| POST | `/ring-test` | `{"sound":"..."}` 立即试听 |
| POST | `/stop` | 立即停掉所有正在响的铃声（不改闹钟状态） |

## 创建字段
- `at`：`HH:MM` 或 `2026-12-18T07:00`（cron 时可为空）
- `repeat`：`once|daily|weekdays|cron`；可省——完整时间自动 once，HH:MM 自动 daily
- `cron`：5 段 `分 时 日 月 周`，周日=0（7 亦可）；日与周同时受限时取 OR（vixie 语义）
- `sound`：`"default"`（用 `sounds/default.wav`，缺失时自动合成 B5×4+E6 提示音；完整赛博朋克版由 `sfxgen/` 生成器生成，取法见 run.md）｜绝对/相对路径（相对插件目录）｜`"tts:文本"`（本地 TTS 念一句，失败回退 default）
- `label`：≤50 字，列表里认它用

## 行为
- 响铃时长 = `ring_seconds`（默认 120s）；tts 只念一遍
- 到点机器关机/服务停：重启后在 `miss_window_min`（15min）内则补响，否则 `data/fired.log` 记 missed（once 置 missed）；已响过的时点靠 `lastHandledAt` 不会二次响铃
- once 响后 status=done（留在列表直到删除）；daily/weekdays 自动挂下一天
- 贪睡：先立即静音当前铃声，now+minutes 再响一次，随后回到原周期（once → done）
- 状态 `data/alarms.json` 原子写；触发日志 `data/fired.log`（fired/late-fired/snooze-fired/missed/sound-missing/no-player）
- `tts_url: "off"` = 禁用 TTS

## 构建与启动
- 见 run.md（构建、起停、配置）
- 跨机：整条拷过去 `go build` 重建，端口冲突就改 config 的 `listen`
