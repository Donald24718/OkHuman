# computer — 前置、命令表、坐标空间、基本循环

## 本机桌面与两机差异

本机桌面/显示/锁屏/依赖/浏览器实值在**本机 `host.md`**（原「两台机器上的桌面」表（2026-11-06 实测）归各台 host.md 各自现取；当时两台都能做 GUI 自动化，其中一台的显示那条 2026-12-11 复核过）。新机器核对方法：
- `loginctl list-sessions`：该用户的图形会话要在 seat0 上 active（前置）
- `ls /tmp/.X11-unix`＋`xdpyinfo :0`：确认 X 显示号
- `which ffmpeg xdotool wmctrl`：依赖齐不齐；桌面装的浏览器清单见 host.md
- 锁屏软件与自动锁间隔：见 host.md（别按旧数防它）

`xusectl` 不在 PATH 里（正常，各台都用全路径调）；二进制位置在本条目 `config.json` 的 `xusectl` 键，从 `xusectl.go` 构建（`go build`）。

## 用法

`XU=<xusectl 位置，见本条目 config.json 的 xusectl 键>`

| 动作 | 说明 |
|---|---|
| `$XU shot [f] [--out f] [--settle ms]` | 整屏截图（本机分辨率见 host.md；f 可作位置参数=落盘路径；锁屏时会提示先 wake） |
| `$XU wake [密码]` | 解锁锁屏（本机锁屏软件见 host.md；密码走显式参数，或 env `OKHUMAN_UNLOCK_PASSWORD`）。**口令不在这里：取 credentials 条目里本机 `host.md` 账户清单「本机登录 / sudo」那一行**（与 sudo 同串，2026-11-26 去重） |
| `$XU move x y` / `click x y [--button left\|right\|middle] [--double]` | 鼠标（坐标=屏幕真实像素） |
| `$XU click x y --target <窗口名\|0xID> [--settle ms]` | **关键点击首选**：显式置顶目标窗→settle(默认300ms)→校验指针下顶层窗确是目标（或其子窗），不过则 exit 4 中止，绝不让点击落在盖窗上（2026-09-13 Thunar 盖窗事故后新增） |
| `$XU right_click x y` / `double_click x y` / `drag x1 y1 x2 y2` | |
| `$XU scroll x y --dx N --dy N` | 滚轮（dy>0 向下，dx>0 向右） |
| `$XU type "文本"` | 输入：ASCII 走 XTest 键入；**中文等非 ASCII 逐码点走 `xdotool key U+码点`**（免剪贴板——xclip 所有权管理有坑（2026-10-31 实测，对照实验见 `LESSONS.md`），本机 xclip 状态见 host.md）。**⚠ 2026-10-01：本动作在微信 4.x 里完全失效（中文、ASCII 都进不去），须绕开它自己逐 keysym 喂 xdotool，见 `typing.md`** |
| `$XU key ctrl+c [--repeat N --interval ms]` | 按键组合（危险组合 ctrl+alt+del/alt+f4 等直接拒绝；Return 有间歇丢失史，重要单键可 `--repeat 2`） |
| `$XU windowactivate <窗口名\|ID>` | 激活+置顶（**xfwm4 有 100-250ms 置顶延迟**，点击前先用 stack 核对） |
| `$XU windowraise <窗口名\|ID>` | 仅置顶（立即生效、无延迟、不动焦点） |
| `$XU windowminimize` / `windowmaximize` / `windowunmaximize` | 窗口状态控制（maximize 走 wmctrl -b） |
| `$XU stack [x y]` | 诊断：指针下（或指定坐标处）顶层窗 + active 窗 + EWMH 堆叠序（ID 归一十进制） |
| `$XU sleep <ms>` | 等待（替代 bash sleep，动作序列内可用） |
| `$XU hold ctrl 800` | 按住不放 |
| `$XU focus 窗口名` | 聚焦（windowfocus，纯键盘定向、无置顶延迟）；后续 type/key 先 focus 再全局 XTest 投递 |
| `$XU open <cmd...>` | setsid 起应用（日志 /tmp/xuse-open-*.log） |
| `$XU diff prev.png [--region x,y,w,h] [--out new.png]` | 像素差异预检（YAVG≈0=没变；小区域务必 --region，否则变化被全屏稀释到 0） |
| `$XU rec start [名字]` / `rec stop` | 一串操作的自动留痕（底图 + 变化格子裁片）；参数、阈值、保留、验证一律看 `rec.md`，不在这里重复 |

## 坐标空间

- 屏幕＝本机屏幕（分辨率见 host.md），动作坐标默认=屏幕真实像素。
- **注入进上下文的图一律是原生分辨率**（shot 出的文件 = 屏幕像素；看图走主进程**内置工具 `view_image`**，2026-12-20 起原 view_image/okattach 插件已删，不缩放不转码）→ 图上读到的坐标就是屏幕坐标，**不需要任何换算**。

## 基本循环（agent 侧）

1. `shot` → 内置工具 `view_image`（`path=`截图绝对路径） → 我看见屏幕
2. 决定动作（click/type/key…）
3. 执行后 `diff <上次截图> [--region …]` 廉价验证；要细看再 shot + view_image

## 失败与限制

- **`$XU sleep 300` 是 300 毫秒，bash 的 `sleep 300` 是 300 秒**。动作序列里的等待一律 `$XU sleep <ms>`；要 bash 等待就写 `sleep 1` 这种小值。睡错了想立刻往下走：`pkill -x sleep`。
- 命令被转后台后**别另起一条操作屏幕的命令**（两条会抢同一个鼠标）。
- **想借现成画图软件命令行批量出图，此路不通**（2026-12-19 实测，一台上 krita 6.0.2.1 是桌面 AppImage，`DISPLAY=:0 XAUTHORITY=$HOME/.Xauthority` + `--appimage-extract-and-run` 能起）：`--export --export-filename` 四组组合（→kra / `--new-image`→png / svg→png / `--file-layer`）全部 rc=0 却**不落任何文件**，也没有 `--shell/--python` → 要 Krita 只能开它 GUI 手工画。要程序出图就走 `drawing`+鼠标拖动（`click.md` §用鼠标拖出笔画）或 PIL。（本机有没有 krita 是本机事实，见 host.md。）
- **exec 外部命令判成功要看产物**（文件大小/内容），不能只看 exit code：曾有 shot 的 ffmpeg 缺 `-y` 而中止、exit code 仍是 0、报"已截图"而文件是 0 字节（已修：加 `-y` + 0 字节即 exit 3）。这版 ffmpeg：metadata 滤镜无 `:d` 选项；signalstats 输出 `YAVG=`（等号）；crop 要分别作用在每个输入上 `[0]crop[a];[1]crop[b]`。
