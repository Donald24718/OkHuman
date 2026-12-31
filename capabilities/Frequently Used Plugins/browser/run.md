# browser — 起实例、生命周期、画像与登录态

## 配置与起停

`config.json` 位于插件目录，不进 git；`config.json.example` 列出必填键。`state_dir` 存状态、临时画像与默认截图，`chrome_path` 是本机浏览器可执行路径。相对 `state_dir` 按插件根解析。缺配置或缺键时启动明确报错，不静默使用默认名册；本机取值见 `host.md`。

## 起停与生命周期

```bash
# 起一个实例（端口由本机选，不写固定端口段），后台跑
(setsid ".../browserd" <port> </dev/null >"<log_dir>/browser-<port>.log" 2>&1 &)
# 持久实例（不自动关）
(setsid ".../browserd" <port> --keep </dev/null >"<log_dir>/browser-<port>.log" 2>&1 &)
# 查状态 / 用完关闭（browserd 5s 内退出并清理）
".../browserctl" <port> status
".../browserctl" <port> close
```

- **默认无头**；**默认 600s 内没有任何 browserctl 动作命令就自动关闭**（`--idle <sec>` 自定义；`--keep` 常驻直到显式 close/kill）。每个动作命令会刷心跳。
- 单实例单进程，不常驻全局——要几个实例起几个，各自独立。
- **`--headed` 不可用**：chromium 起来了但 CDP 8s 未就绪即放弃。要真实窗口：手工起 chromium（`DISPLAY` + 自建 `--user-data-dir`），真实鼠标走 computer 插件。

## 共享实例（多 agent 共用一份登录态）

默认每个实例"即用即焚"：全新 profile，实例退出登录态即灭。要共用一份登录状态：

- `browserd <port> --shared`——端口由本机选。共享实例**持久**（不空闲自动关）：登录态活在运行的进程里；临时画像位于 `state_dir`，**进程被杀才灭**。持久登录态改用 `--data-dir`。
- **全局至多一个**：端口写在指针文件 `<state_dir>/okhuman-browser-shared.port`（O_EXCL 互斥），再开第二个会快速失败并提示用已存在的那个。
- 共享实例上的 `browserctl <port> close` 是**软关闭**：只关 tab（保留 1 个页面——页面归零会触发 chromium 清 session cookie），进程继续活、登录态保留。清掉全部状态：`kill <daemon_pid>`（daemon_pid 在 `<state_dir>/okhuman-browser-<port>.state` 里）。
- 临时实例与共享实例可并存，行为不变。

agent 找/起共享实例：

```bash
SHARED_PORT=$(cat "<state_dir>/okhuman-browser-shared.port" 2>/dev/null)
if [ -z "$SHARED_PORT" ]; then
  (setsid ".../browserd" <port> --shared </dev/null >"<log_dir>/browser-<port>.log" 2>&1 &)
  sleep 3   # 等 CDP 就绪
  SHARED_PORT=<port>
fi
".../browserctl" "$SHARED_PORT" open https://example.com
```

**多 agent 同实例的 tab 隔离**：调 browserctl 时设 `OKH_BROWSER_AGENT=<自己的实例id>`（限字母数字 _ -），"当前活跃 tab"记录按 agent 分文件，互不串；建议各 agent 用 `new` 拿自己的 tab、用 `tab <index>` / `close_tab <index>` 显式操作。

## 登录态放哪儿：`--shared` vs `--data-dir`

| 需求 | 用什么 | 登录态活多久 |
|---|---|---|
| 多个 agent 共用一份、当次开机内复用 | `--shared` | 活在**运行的进程**里；杀进程 / 重启机器即灭 |
| 扫码登录一次，**跨重启 / 重开机**长期复用 | `--data-dir <dir>` | 画像落盘到该目录；cleanup 只删临时目录，**持久目录保留** |

两者可叠加（`--shared --data-dir <dir>`）。`--data-dir` 的目录里就是账号凭据：**放在插件目录之外**（不要放进源码仓，避免被同步或索引扫到），权限 600，不进 git。

扫码登录一次、之后长期用（B 站为例，完整流程见条目 `bilibili` 的登录态文档）：

```bash
PROF=<持久画像目录，本机值见 host.md>
mkdir -p "$PROF"; chmod 700 "$PROF"
(setsid ".../browserd" <port> --data-dir "$PROF" --idle <秒数> </dev/null >"<log_dir>/browser-<port>.log" 2>&1 &)
sleep 3
".../browserctl" <port> open https://passport.bilibili.com/login
".../browserctl" <port> screenshot --out <临时图片路径>   # 内置 view_image 读出二维码给主人扫码
".../browserctl" <port> cookies bilibili                    # 扫完导出含 SESSDATA 的 Cookie 头
```

## 架构与状态文件

```
agent ──bash──> browserctl ──WS/CDP──> chromium(headless, :port)
                      │ 刷心跳
                      ▼
                 browserd（守护：空闲 600s 杀 chromium 退出 / --keep 持久）
```

- **browserd**：起 chromium（CDP 监听指定端口）、写心跳文件、空闲超时看门狗。
- **browserctl**：动作 CLI，每次短连接 CDP 执行一个动作后退出，每个动作刷心跳。
- **状态文件**（`state_dir`，进程与本机保留策略见 `host.md`）：`okhuman-browser-<port>.hb`（心跳，mtime=最后活动时间）、`.state`（daemon_pid/chrome_pid/keep/started_at）、`.active[-<agent>]`（活跃 tab targetId）、`.taborder`（tab index 持久化顺序）、`.stop`（close 信号）。

## 依赖

- Go（`cmd/browserctl`、`cmd/browserd` 两个独立二进制；依赖仅 gorilla/websocket）
- 本机 chromium/Chrome：`chrome_path` 必填，见 `config.json.example`；缺配置或缺键明确报错

## 失败与限制

- **路径含空格**（`Frequently Used Plugins`）——命令里一律带引号。不加引号的 `cd %s && setsid %s` 这类拼接脚本会在含空格目录上短路（okmon 起服务 2026-09-21 起一直失效即此因，已修）。
- 实例会自动关（默认空闲 600s）→ 隔了一会儿再用，先 `status` 确认还在，不在就重起（临时实例的 profile 也随之清）。
- 临时状态与画像在 `state_dir`：本机保留策略见 `host.md`；持久登录态必须显式用 `--data-dir`。
