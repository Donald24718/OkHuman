# gpu-window — 边界与排障

## 边界（不粉饰）
- **只在服务空闲时切**。被换出的进程 CPU 侧照常活（读文件、打日志都行），但任何触碰显存的调用会阻塞 → 所以它的 `/v1/models` 仍返回 200、真生成请求挂到超时。**别拿探活当可用判据。**
- **gates 只看提交那一刻，防不了之后进来的请求。**被切出去的服务要是收到真请求就可能直接崩（2026-11-08 实测一次段错误 139）；**它崩了会被自己的服务单元自动拉起并把显存抢回去，窗口就悄悄关了**（2026-12-12 实测：段错误后 15 s restart、卡又占满，下一次操作直接 OOM 才发现）→ 要长时间占卡就 `stop` 它的单元，别只 `yield`。
- **换回要求那张卡仍够它用** → 窗口里别让别的进程把整卡吃满。
- **换出的量要有 host 内存接得住**（这台能接多少见 `host.md`）。
- **成本与体量成正比**，不是常数；实测秒数只在 `host.md`（有一条 14 GB 级的样本，2026-11）。
- **不保证任何进程都兼容**（CUDA 对 UVM、GPUDirect 这类有限制）→ 新接入的服务先 `status`，再试一次 `yield`。**有的后端 `resume` 必然失败**：`restore: OS call failed or operation not supported`，卡完全空着也一样（2026-11-14 实测本机某后端）→ 它的"换回"只能靠重启它的服务单元（冷启动代价见 `host.md`）。给它让卡之前先接受这个代价：那段时间它是**真不可用**（探活仍 200，生成挂到超时）。
- **驱动要先查**：五个 `cuCheckpointProcess*` 符号没有导出就整条不通（取法见 `host.md` 字段契约 §5）。

## 排障
| 现象 | 原因 / 办法 |
|---|---|
| `map` 什么都不输出 | nvidia-smi 的查询参数写错了：要 `--query-gpu=…` / `--query-compute-apps=…` |
| `getstate`/`restore`/`lock` 报错 | 三种，别照黑话猜：①"OS call failed / not supported" 且 `status` 显示 CHECKPOINTED 而卡是空的 = 该进程**不支持驱动 checkpoint 还原**，别再重试 `resume`；②"initialization error" = 那个 pid **当前不持有显存**（没在用卡，或已让卡），不是驱动不支持；③服务名被当 pid 解析。2026-12-26 起工具把这三类分开成人话（含"换回用 resume"这类指向），按它说的做 |
| `status` 显示 2 | = CHECKPOINTED，是**已成功让卡**，不是错误（枚举 0 RUNNING/1 LOCKED/2 CHECKPOINTED/3 FAILED） |
| `yield` 卡在 lock 不动 | 该进程正在跑请求（API 会等它静默）→ 先看它的 gates |
