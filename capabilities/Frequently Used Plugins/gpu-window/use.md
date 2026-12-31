# gpu-window — 用法、pid 来源、怎么编译

## 唯一的 pid 来源：显存归属
`map` 列出每张卡上「哪个 pid 占多少、对应 config 里哪个服务」。**不要拿服务单元的 MainPID 去切**：多进程服务打在 MainPID 上会**"成功但无效"**——状态变成 CHECKPOINTED 而显存不动（2026-11-08 实测）。多进程服务要把每个持有显存的进程都写进 `match`。

## 命令
```bash
go build -o gpu-window .        # 只依赖 libcuda（-lcuda），不需要 CUDA 头文件；go 在哪见本机 host.md
./gpu-window map                 # 每张卡的显存归属 + 哪个是登记的服务（pid 从这里取）
./gpu-window status <服务名|pid>
./gpu-window yield  <服务名|pid> [--force]   # 换出到内存 = 让卡
./gpu-window resume <服务名|pid>             # 换回来
./gpu-window window <服务名> --for 120 | --cmd '…要做事的命令…'   # 让卡 → 做事 → 无论成败都换回
```
退出码：`2`=闸门拦下（有实例正在 run）｜`3`=该服务标了 protected｜`4`=配置缺失（没有 `config.json`，报错会说清去哪儿照 example 建）｜`1`=其它错误（含配置读不了、pid 不存在）。
`map` 不需要配置就能跑（没登记的服务显示 `[未登记]`）；其余子命令没有配置就一律按 `4` 失败，**不会**把服务名当 pid 硬试——那样只会得到一句像驱动问题的 `OS call failed`。

## 编译取法（本仓不带二进制）
源码 + `go.mod` 在条目目录里；`go build -o gpu-window .` 就能出。链接的 `-lcuda` 由驱动提供，**不需要装 CUDA toolkit**。能不能用取决于驱动里的 `cuCheckpointProcess*` 符号，见 `limits.md`。

## 测试
`go vet ./...`、`go test ./...`（不依赖 GPU）：`match` 的字符串/数组两种写法、两段 nvidia-smi CSV 解析、**只挑出持有显存的 pid**（MainPID 陷阱）、闸门的 `running` 判定、state 枚举映射、按端口取实例令牌、真把 Bearer 头发出去、读到 401/500 不算空闲、换令牌后只重试一次、curl 超时不算"那台没起"。测试里的地址用 RFC 5737 文档保留地址，不指本机任何服务。
