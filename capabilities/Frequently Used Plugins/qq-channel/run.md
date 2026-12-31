# qq-channel — 起停、重建、配置与运行时数据

## 启动 / 停止 / 重建

- **日志落点 = 当前真在跑的那个 unit 的 `StandardOutput`**：先 `systemctl --user list-units | grep -i qq` 看真在跑的是哪个单元，再 `systemctl --user cat <unit>` 看日志去哪；别默认在 journal——（2026-11-30 观测）当时真在跑的竟是另一个名字的 transient 单元（systemd-run 起的、无 Restart），enabled 自启那个当时 inactive。本机具体单元名、日志落点与部署现状（含"不一致保持现状"的决定），见本目录 `host.md`。
- 两边后果要分清、别再说反：**重启后** transient 单元消失、enabled 自启接管，QQ 不掉（日志回 journal）；**重启前**这段窗口里 `systemctl --user restart/status` 管不到正在干活的进程，日志也在内存盘那个文件里（重启即丢）。所以查之前先 `list-units` + `cat <unit>` 确认谁在跑。
- 交回 / 重启：`systemctl --user restart <本机桥 unit>`——新桥接管租约，旧的「让位退出」（见下）；确认日志就 `tail -n 80 <上面查到的那个文件>`。
- **临时起一个测试桥要加 `--takeover`**（12-08 改：不带它就不抢——发现已有活着的桥就等最多 10s，它还在做工就 exit 3 退出，绝不再把常驻那个挤掉；旧行为：新桥一写令牌旧桥就让位退 0 且不会被拉起 → `outbox` 这种打错/被误当起服务的调用会停掉生产桥，待发文件压了 10 分钟没人发）。加了 `--takeover` 且旧桥让位后，测完仍要 `systemctl --user restart <本机桥 unit>` 交回。`attach` / `outbox` 只投文件/只列队，不起桥、不碰租约；打错的子命令 exit 2 并列可用命令，不会走到起服务。
- 跑：`cd "<本目录>" && ./okhuman-qq-bridge`
- 改完源码后重建（Go 工具链装法与位置见 `host.md`）：

```bash
cd "<本目录>" && go build -o okhuman-qq-bridge okhuman-qq-bridge.go
```

  依赖只有 go.mod/go.sum 里的 `github.com/gorilla/websocket`；本机 module cache 没有它就先 `go mod download`（走默认代理拉一次），之后构建不需要网络。

**改完源码 = 没干活，重编 + 真实启动验证 = 才干完**（2026-09-20 老 bug 复发的根因就是忘了 go build，详见 `LESSONS.md`）。

## 配置（本目录 config.json，config.json.example 为模板）

- `instances[]`：要接入的 OkHuman 实例（`{ id, url }`），id 不可重复，**必填**
- `bots[]`：QQ 开放平台凭据 + 绑定：`app_id` / `client_secret` / `channel_id`（c2c 形如 `c2c:<openid>`）/ `instance` / `max_msgs_per_min`（默认 20），**至少一个有效 bot**（app_id + client_secret 均非空）
- `data_dir`：运行时数据目录。**相对路径按可执行文件所在目录解析**（`pluginRoot()`：exe 目录里有 config.json 即用之，否则回退 `.`）；绝对路径直接用（默认 `data`）
- `data_root`：上游实例数据目录根——实例令牌按 `<根>/okhuman-<端口>/auth-token` 现取；env `OKHUMAN_DATA_ROOT` 优先；**都没设就不猜**（不带头＝旧实例不鉴权行为）
- `enabled`：总开关（默认 true）；false → 桥不启动（`attach` 报"没有桥在跑"）
- `markdown_enabled`：markdown 消息（md=2）开关（默认 true）
- `commands_enabled`：QQ 侧控制指令开关（默认 true）；`command_openids`：sender openid 白名单（空 = 该 bot 绑定的渠道内所有人可用）
- `reconnect_ms` / `reauth_ms` / `heartbeat_ms`（默认 3000 / 30000 / 30000）；`max_queue_per_min` / `max_msg_chars` / `send_fail_stop`（默认 100 / 4000 / 5）；`ack_message`：ACK 文案（默认「收到」）
- `client_secret` 不入日志；config.json 已 gitignore（真实凭据不入库）

## 数据与状态（本目录 data/，已 gitignore）

- `channels/qq/tokens/<botId>.json`：access_token 盘缓存（原子写；QQ 返回的 `expires_in` 兼容字符串/数字两种形态，`json.Number` 解析——2026-09-19 修的移植 bug）
- `channels/qq/msg_seq`：c2c 消息序号持久化（QQ 要求单调递增，重启从盘恢复，归 1 可能被拒）
- `channels/qq/bridge.gen`：单实例**让位令牌**（2026-11-08 起取代 bridge.lock；内容 = 当前持有者的随机令牌，不含 PID；PID 会被复用，不能拿来判活）。**12-08 起默认不抢占**：起服务先看这文件的 mtime＝持有者的**心跳**（看门狗每 2s 重写一次），6s 内有心跳就不起、exit 3；只有 `--takeover` / `QQ_BRIDGE_TAKEOVER=1` 才主动接管，被接管的旧桥 2s 内自检令牌不是自己就退 0。持有者收到 SIGTERM/SIGINT 会删掉自己的令牌 → `systemctl restart` 不必等心跳过期；进程被硬杀没清令牌时，心跳一停 6s 后新桥自动接管，所以也不会再有陈旧锁挡门。

## 目录

```
okhuman-qq-bridge        可执行文件（gitignore，go build 产物）
okhuman-qq-bridge.go     全部源码（单文件）
config.json / config.json.example
data/                    运行时数据（token / msg_seq / 让位令牌）
archive/                 迁移前日志存档（本机文件，不进 git）
```

## 失败与限制

- ⚠️ **data_dir 在启动时算定**：移动本目录后，存活进程仍写旧绝对路径（2026-09-21 重排插件目录后数据落回旧根目录就是它）。挪目录必做三件事：杀旧桥 → 迁移 data（token/msg_seq 取新的）→ 新路径重拉。`readlink /proc/<pid>/cwd` 可确认进程实际位置。

## host.md 字段契约

`host.md` 不进 git，但**必须有这几节**，缺一条就要在那台重测才能用：

1. **桥部署**：本机桥的单元名（含是否存在 transient 单元）、enabled 状态、`StandardOutput` 日志落点（journal / append 文件＋路径）、`Restart` / `RestartPreventExitStatus` 设置。
2. **日志观测**：具体日志文件路径或 `journalctl` 命令；transient 单元与自启单元并存时的现状。
3. **上游实例名册**：本机 config.json 的 `instances` / `bots` 绑定（接了哪些实例、绑了哪些 bot）。
4. **数据目录根**：`OKHUMAN_DATA_ROOT` env / config `data_root` 的取值（桥取实例令牌用的根）。
5. **Go 工具链**：安装路径与版本（go build 用）。
6. **对端**：对端机器的桥（单元、日志落点、插件真身路径、msg_seq 预置历史）。
