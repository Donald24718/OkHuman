# cron — 起停、重建、配置与数据

```bash
PORT=8601                                       # 插件默认端口；改过 config server.port 就用实际值
cd "<本目录>" && (setsid ./okhuman-cron < /dev/null > /tmp/okhuman-cron.log 2>&1 &)
curl -s "http://127.0.0.1:${PORT}/health"      # 探活（列各实例 + 任务数）
pkill -x okhuman-cron                          # 停止（-x 精确匹配进程名；同机多实例共用此二进制时按 pid 杀）
go build -o okhuman-cron .                     # 改完源码必须重编（改完源码 = 没干活）
```

迁到专用部署目录时**不要手挑文件**：按条目文件表整份拷（含 `webui/`——管理页 `/` 按 exe 所在目录每请求现读 `webui/index.html`，缺→503，启动时不报错；2026-12-27 首迁即漏搬，验活照出）。

纯标准库、零第三方依赖，构建不需网络。本机当前部署状态（是否在跑、由谁托管、日志落哪、config 实值）见本目录 `host.md`；若本机有 okmon（若本仓尚无该条目，按此描述在各台源语料里找），cron 也可由它的服务表一键启停。

⚠️ 测试收尾：自己起的短命测试进程用 setsid 起、按 pid（pidfile）kill，别按二进制名 `pkill -f`——同名二进制会同时命中本机或别台的生产进程（2026-12-27 实测带掉过生产桥）。

## 配置（本目录 config.json，gitignore；模板 config.json.example）

`server.host/port`（默认 8601）、`tick_ms`、`catchup_max`、`data_dir`（相对路径按可执行文件所在目录解析）、`data_root`（上游实例数据目录根，即 `okhuman-<端口>` 所在目录；env `OKHUMAN_DATA_ROOT` 优先，都没设就不猜＝入队不带头）、`instances[]`（必填，缺/空/id 重复 → 启动即 fatalf，报错会说清去哪儿照 example 建）。

改 config 后必须重启进程。

## 数据（本目录 data/，gitignore）

`data/<inst-id>/cron.json`：该实例全部任务，实时原子写（tmp+rename）。运行记录（`recent_runs`，近 20 条）**随 cron.json 一起持久化**，重启不丢（旧记录里的 `reply_chars` 字段已废弃，读回时按 0 处理，不会因此丢记录）。

⚠️ `data_dir` 在启动时算定：挪本目录后存活进程仍写旧绝对路径 → 杀进程、迁 data、新路径重拉。

## 本机字段契约（host.md）

`host.md` 不进 git，但**必须有这几节**，缺一条就要在那台重测才能用：

1. **部署状态**：常驻进程怎么起的（setsid 行 / okmon 服务表 / systemd 单元）、当前是否在跑、日志落点（`/tmp/okhuman-cron.log` 或别处）
2. **config 实值**：`instances[]` 实际排了哪些实例（id→url）、server 端口
3. **数据目录根**：`OKHUMAN_DATA_ROOT` 环境变量是否设、config `data_root` 实际取值
4. **Go 工具链**：安装位置与版本（构建用）
5. **对端**：对端机器上 cron 的部署状态（如有；没有就写负事实）
