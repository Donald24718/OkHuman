# alarm 构建 / 启动 / 配置

## 构建
- Go 单文件、无第三方依赖：`cd "<本目录>" && go build -o alarm .`
- Go 工具链的装法与位置：见本目录 host.md
- 改完源码＝没干活：重编后真实启动验证才算干完

## 铃声（可选）
- `sounds/default.wav` 缺失时自动合成 B5×4+E6 提示音（`synthesizeDefaultSound`），不阻塞使用
- 完整 80s 赛博朋克版＝`sfxgen/` 生成器（纯代码合成，无第三方依赖）：`cd sfxgen && go run .`（sfxgen 是独立 module，不能在插件目录根 `go run ./sfxgen`），默认输出 `../sounds/cyberpunk_full.wav`（可用参数 1 指定别处），改名 `default.wav` 覆盖即生效
- 试听：`POST /ring-test`

## 起停
- 短命测试：`(setsid ./alarm < /dev/null > /tmp/alarm-test.log 2>&1 & echo $! > /tmp/alarm-test.pid)`；收尾按 pid：`kill "$(cat /tmp/alarm-test.pid)"`——**别按二进制名 pkill -f**：二进制名叫 `alarm`，同机生产单元 ExecStart 也是这个二进制，名字匹配会同时命中两边（另一条目 2026-12-27 实测带掉过生产单元）
- 常驻：systemd user 单元，单元名形如 `alarm-<端口>`。本机当前部署状态（单元名、enabled、`ExecStartPre`、日志落点）见本目录 host.md

## 核实在不在跑
- `curl -s http://127.0.0.1:<端口>/` → `{"ok":true,...}`；`ss -ltnp` 看监听

## config.json（必填，不进 git）
| 键 | 说明 |
|---|---|
| `listen` | `":"+端口` 形式；省略＝插件默认端口 8610 |
| `ring_seconds` | 响铃时长（秒），默认 120 |
| `miss_window_min` | 补响窗口（分）：省略＝默认 15；**显式 0＝不补响**（与省略不同义）；负数报错；超窗记 missed |
| `tts_url` | 本机 TTS 端点；**省略或 `"off"`＝禁用 TTS**（铃声走 wav/合成音，代码无内置 TTS 地址） |
| `data_file` | 闹钟状态文件，默认 `data/alarms.json`（相对按可执行文件目录解析） |
| `sound_dir` | 铃声目录，默认 `sounds` |

- 缺 `config.json` 或解析失败→启动时报错退出，**不用默认配置**（照本目录 `config.json.example` 填）

## 数据与状态
- `data/alarms.json` 原子写（tmp＋rename）；进程重启不丢
- `data/fired.log` 触发日志（fired / late-fired / snooze-fired / missed / sound-missing / no-player）
- `data_file` 启动时算定：挪目录＝杀进程→迁 `data/`→新路径重拉
- 播放器：ffplay 或 paplay（取先找到的）；两者都没有＝铃声静音（日志 no-player）

## 测试
- `go test -count=1 ./`（纯函数：cron 解析与 dom/dow OR 语义、computeNext/prevFire、loadConfig 缺配置/默认/TTS、validate 推断）

## host.md 字段契约（不进 git，但**必须有这几节**，缺一条就要在那台重测才能用）
1. 部署状态：单元名（形如 `alarm-<端口>`）、enabled、`ExecStartPre`、Restart 策略、日志落点
2. 监听端口与 config 实值：上表各键（含 `tts_url` 指向哪台 TTS 服务）
3. 当前铃声：`sounds/` 里哪个文件在用、`ring_seconds` 实值、怎么来的（sfxgen 生成命令 / 自动合成 / 手工放）
4. 音频输出：ffplay/paplay 装没装、用户会话有无音频输出
5. Go 工具链：装法与路径
6. 对端：对端机部署状态（部没部署、单元、端口）——功能层不写对端事实
