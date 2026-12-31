# okmon — 启动、API、配置与服务表

四块能力：① 显卡使用（nvidia-smi 每卡利用率/显存/温度/功耗 + 显存占用进程，自动标注对应 OkHuman 服务）；② OkHuman 系 Go 常驻进程的状态/内存/CPU/运行时长，webui 里一键启停；③ 实例界面入口（iframe 内嵌各实例自己的 webui）；④ 自动追踪配置表之外的一切 Go 版 okhuman 进程（comm 精确 `okhuman`，标注"自动追踪"，可停无启动按钮，进程退出后自动消失）。Go 单二进制（`main.go`），无外部依赖，挂掉不影响主进程。

## 启动 / 停止

```bash
cd "<本目录>"
go build -o okmon .
setsid ./okmon </dev/null > /tmp/okmon.log 2>&1 &     # 停止：pkill -x okmon
```

- webui：`http://127.0.0.1:<端口>/`（端口在 config.json，插件默认 8496；2 秒自动刷新）
- API：`GET /api/state`（全量状态 JSON，okhuman 实例条目带 `instance: true`）、`POST /api/services/start`、`POST /api/services/stop`（body `{"name":"<服务名>"}`）
- **核实本机是否在跑**：`pgrep -x okmon`（comm 精确）＋ `ss -ltnp` 看监听端口。本机部署状态（单元/未部署）、实际服务表 → 见本目录 `host.md`。
- 二进制必须叫 `okmon`（自动追踪与 stop 按 comm 定位，名字即身份）。

## 配置（config.json）

```json
{ "port": 8496,
  "services": [
    { "name": "<服务名>", "label": "<显示名>", "port": <监听端口>,
      "start": "./<二进制>", "workdir": "<服务目录>" }
  ] }
```

- `port` > 0：按**监听端口**定位进程（最可靠，okhuman 实例必须用这个——两个实例 comm 同名）。
- 无 `port` 时用 `match`：≤15 字符且不含 `/`、空格 → `pgrep -x`（comm 精确名）；否则 `pgrep -f`（cmdline 模式，慎用，会误中路径里含该串的其他进程）。
- `start`：相对 `workdir` 的启动命令，okmon 以 `cd workdir && setsid <start>` 完全脱离方式拉起，日志进 `/tmp/okmon-<name>.log`；启动后轮询 12 秒确认进程/端口出现才报成功。
- `cli: true`：纯 CLI（无常驻进程），webui 不给开关按钮。
- 缺 `config.json` → 明确报错退出（不用默认服务表）；键的完整形状见 `config.json.example`。
- **改 config.json 后需重启 okmon 生效**（`pkill -x okmon` 再拉）。
- 自动追踪条目名形如 `okhuman-extra-<pid>`，webui 停止按钮直接按该名调 `POST /api/services/stop`；无启动按钮（没有配置的 workdir）。

## 服务表

**权威是本目录 `config.json`**（改它即改行为，重启生效）；本机实际服务表与部署状态 → 见本目录 `host.md`。不在表里的服务（推理后端、TTS/ASR、ComfyUI 等）okmon 不管理，只在显卡面板里以进程名出现。

## host.md 字段契约

`host.md` 不进 git，但**必须有这几节**，缺一条就要在那台重测才能用：

1. **部署状态**：单元名/enabled 状态/二进制所在目录，或"未部署"；核实法＝`pgrep -x okmon`＋`ss -ltnp`。
2. **监听端口**：本机 okmon 实际端口（插件默认 8496）。
3. **服务表**：本机 config.json 实际 services（name/定位/start/workdir 逐项）。
4. **Go 工具链**：安装路径与版本。
5. **对端**：对端机器上 okmon 的部署形态（user 单元还是 system 单元）、服务表差异。

## 测试

`go test ./...`：shellQuote（含空格/单引号）、ss 输出解析、定位落空返回 0。外部命令（ss/pgrep/nvidia-smi）不 mock——真跑在干净目录里验 `/api/state` 与缺 config 的报错。
