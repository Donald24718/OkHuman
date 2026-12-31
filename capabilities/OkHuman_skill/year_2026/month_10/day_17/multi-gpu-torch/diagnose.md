# 排障顺序（照这个顺序，别跳步）

1. 看报错有没有 `Tried to allocate` → 没有就直接去铁律二（选卡），**不要调任何显存参数**（两种 OOM 的判别见 `rules.md`）。
2. 有 → 打印真实占用：`torch.cuda.memory_allocated(<正确的 device 序号>)`。**注意不传序号时统计的是 current device（默认 cuda:0），会看到假的 0.00 GiB**（2026-10-17 我自己踩过）。
3. 确认精度：sm_70 用 fp32/fp16，不用 bf16（`rules.md` 铁律四）。
4. 最后才考虑 batch / 分段 / 步数 / `PYTORCH_CUDA_ALLOC_CONF=expandable_segments:True`。

## 不报错但明显变慢：先查功耗墙，别当软件退化

```bash
nvidia-smi -i <n> --query-gpu=clocks.sm,clocks.max.sm,power.limit,power.draw,utilization.gpu --format=csv
```

判据：`clocks.sm` 明显低于 `clocks.max.sm`，且 `power.draw` 顶在 `power.limit` 上 → 是**功耗墙**，不是代码退化。实测形状（2026-10-17，一张限到 150W 的 sm_70 卡）：`clocks.sm` 被压到 max 的一半左右，某生成任务步速从 1.7s/it 涨到 22–36s/it。这台的每卡 `power.limit` 与 `clocks.max.sm` 见 `host.md`。

**重启服务通常无效**，而且重启后第一条请求要重载文本编码器（模型越大越久），只会更慢。先确认 `power.limit` 与是不是被别的进程占着功耗，再考虑改代码。

## 核对对端（换机或对照另一台时）

卡表、占用、功耗墙**一律现取**，别把另一台的卡号、UUID、"这张留给谁"抄进正文——源条目里"这张卡空闲，留给 ComfyUI"那句，到 2026-12-26 现取时那张已经占着 15.8 GiB（这就是它不进 git 的理由）。

```bash
nvidia-smi --query-gpu=index,name,uuid,power.limit,clocks.max.sm,memory.used,memory.total --format=csv,noheader
nvidia-smi --query-compute-apps=gpu_uuid,pid,used_memory --format=csv,noheader   # 谁占着，再用 pid 反查进程
```
跨机就 SSH 到那台跑同两条；两边的卡表各自记在**那台自己的** `host.md`，本文件不存对照。
