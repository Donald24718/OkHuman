# agent-wire — 配置与构建

`config.json` 与可执行文件同目录；**不再写 `self`**。

```json
{"data_root": "<可选，见下>",
 "peers": [
   {"name":"<同机 agent 名>","url":"http://127.0.0.1:<端口>"},
   {"name":"<跨机 agent 名>","url":"http://<对端地址>:<桥端口>","token":"<对端 lan-bridge token>","inst":"<上游端口>"}]}
```

- 本机实例直连 `127.0.0.1:<port>`；**跨机走对方的 lan-bridge**（带 `token`，用 `Authorization: Bearer`）；**本机直连不用配 token**——实例把生效令牌写在它数据目录的 `auth-token`，按端口现取（`<数据目录根>/okhuman-<端口>/auth-token`；数据目录根从哪来：实例内 = 主程序注入 `OKHUMAN_DATA_ROOT`；**终端手跑** = 在本目录 `config.json`（与可执行文件同目录；要换文件用 `AGENT_WIRE_CONFIG`）顶层写 `"data_root": "<数据目录根>"`——实例数据目录就是它下面按端口命名的 `okhuman-<端口>`。两处都没有时的现象照抄给你：同机直连 peer 不带任何凭据，`list` 显示 `离线 [HTTP 401]`，行尾是 `← 401：本地没有按端口可取的令牌——数据目录没声明（实例内由主程序注入；终端手跑要在 config.json 写 data_root），跨机 peer 则要在 config 里写 token`——那句话就是取法本身。编译默认值已删（2026-12-26：机器值一律从配置来）；两处都有时 `token` 优先，**桥挂多实例时 peer 必须写 `"inst":"<上游 id>"`**（缺了桥直接 400，不再静默落默认实例）；桥的白名单需要 `/status`、`/events/poll`、`/enqueue`（默认已放开）。
- **「我自己」由跑我的实例声明**：主程序起工具子进程时注入 `OKHUMAN_SELF_URL` 与 `OKHUMAN_DATA_DIR`（`internal/tools.SetSelfID`，2026-11-11），回信目标与等待目录都跟着它走。各实例的 config 里已删掉 `self`（2026-11-11，主人定）：字段仍被代码认，只作手跑兜底，**2026-11-12 已删掉该兜底**（同机两实例共用一份配置会认错人）。起因：8452 直接用了 8451 的这份 config，回信投进 8451、两个实例的等待记录落在同一目录互相搅。`list` 从此不标「(我自己)」——agent 自己知道哪个是它。

## 构建

```bash
cd "<本目录>" && go build -o agent-wire agent-wire.go   # 只用标准库
```
