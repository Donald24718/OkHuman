# lan-bridge — 构建、启停、配置

## 构建（本仓不带二进制）
```bash
cd "<本目录>"
GOPROXY=off GOSUMDB=off go build -o okhuman-lan-bridge .   # 只用标准库，不需要网络
```

## 启动
参数是插件目录（config.json 从那个目录读）：
```bash
./okhuman-lan-bridge "$PWD"
```
`/healthz`（免鉴权）是探活端点：`{"ok":true,"instances":N}`。

## config.json（本机绑定，不进 git）
`config.json` **必填**：缺失时桥明确报错退出、指到 example 照建，不用默认名册。照 `config.json.example` 复制为 `config.json`；键名与填的是哪类东西以 example 为准，此处不重述。缺键时的默认行为：

- `listen.host` / `listen.port`：缺省 `0.0.0.0` / 插件默认端口 8602。
- `token`：留空 → 首启自动生成 32 位 hex 写回本文件（权限 600），不打进日志。
- `default_instance`：空 → `instances` 第一条。
- `data_root`：空且 `OKHUMAN_DATA_ROOT` 也没设 → 取不到上游实例令牌（删掉该头，即旧实例行为）。
- `instances`：**必填**，空 → 报错退出。
- 改 config 后**必须重启桥**（没有热加载）；按端口取 pid（`ss -ltnp` 找本桥端口那一行），❌ 别 `pgrep -f lan-bridge`（会打到其它实例的桥）。

## 本机怎么部署（机理层）
- 用 **user 单元**（单元名形如 `lan-bridge-<端口>`）：`systemctl --user list-units | grep lan-bridge` 看本机部署；单元的具体字段（日志路径、Restart 策略）各机不同，见本目录 `host.md`。
- ❌ **别 setsid 起桥**：setsid 不脱 systemd cgroup，本实例单元重启时桥连坐被杀（2026-11-05 实测）。也别手工起——手工起的会和单元抢端口。
- **实例级桥**：配置放 `inst-<tag>/config.json`，启动时把该目录当插件目录传入（单实例独立桥、独立端口）。本机有哪些见 `host.md`。

## host.md 字段契约（这条能力在新机活着的条件）
`host.md` 不进 git，但**必须有这几节**，缺一条就要在那台重测才能用：
1. **桥部署**：单元名、WorkingDirectory、ExecStart、日志路径、Restart 策略。
2. **本机监听**：本机 config.json 的 listen 值，以及实际可探活的地址。
3. **上游实例名册**：本机 config.json 的 `instances`（id → url）、`default_instance`、token 存放位置。
4. **数据目录根**：桥从哪取 `OKHUMAN_DATA_ROOT`（单元 env / config `data_root`）——它决定上游令牌按端口取的路径。
5. **实例级桥**：本机有哪些 `inst-<tag>/` 目录（端口、上游）。
6. **对端**：若本桥上游还有跨机 TCP 入口枢纽（entries 机制）——位置、UP 表、改法，以及判据（入口页只有枢纽机本机取得到）。

## 测试
`go vet ./...`、`go test ./...`（不需要网络、不需要配置）；测试清单见 `forward.md`。
