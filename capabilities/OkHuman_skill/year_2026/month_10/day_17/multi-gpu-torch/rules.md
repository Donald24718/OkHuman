# 四条铁律（机理层；卡号与 UUID 一律见本目录 `host.md`）

## 铁律一：torch 的卡序号 ≠ nvidia-smi 的序号

实测成立（2026-10-17，torch 2.8.0+cu128）：torch 的枚举顺序与 `nvidia-smi -L` 不同，且**这个 build 不支持的架构会被排到末位**（混装机器上是把 `sm_50` 那张放最后）。
**照 nvidia-smi 的编号写 `device='cuda:2'` 会打到完全不同的卡上。** 别猜，跑这段拿映射，把结果记进 `host.md`：

```python
import torch
for i in range(torch.cuda.device_count()):
    p = torch.cuda.get_device_properties(i)
    print(i, p.name, 'sm_%d%d' % (p.major, p.minor), p.uuid)
```

## 铁律二：用 UUID 只暴露一张卡，脚本里一律写 `cuda:0`

唯一可靠的写法（2026-10-17 实测，一次就通）：

```bash
CUDA_VISIBLE_DEVICES=<host.md 卡表里那行的 GPU-…> \
  <venv>/bin/python 你的脚本.py     # 脚本里 device='cuda:0'
```

按 nvidia 序号写 `CUDA_VISIBLE_DEVICES=2` **在混装机上不可靠**（实测会出现"设了 2，torch 看到的还是别的卡"）。`GPU-<uuid>` 形式则完全确定，且换机器只改 `host.md`。

**为什么必须只暴露一张**：进程若给所有卡建 CUDA context，其中不被该 build 支持的那张（例如 `sm_50`）会让 **kernel launch 失败，而 PyTorch 把它报成 `CUDA error: out of memory`**。显存其实一点没满。

**这个 build 支持哪些架构，第一次真正初始化 CUDA 时它就说了**（触发点不是 import 本身：两条检查函数挂在 `_lazy_init` 上，`torch.cuda.device_count()` 走 NVML 路径不触发它——2026-12-26 读 2.8.0 源码核过）：它会连打 `UserWarning`，列出所支持的计算能力区间——不含你那张的 sm 就别指望它兜底，而且它会被排到枚举的**末位**。
第二次独立复现（2026-12-26，另一张混装小卡的机器）：torch 的 0/1/2 对应 `nvidia-smi` 的 1/2/3（整体偏一位），不被支持的那张 `sm_50` 排在末位；首次真正初始化 CUDA（也就是本条目下面的枚举设备）时三条 warning 同现——照那条取法跑，warning 一定在结果之前打出来。

## 铁律三：分清两种 "out of memory"（最有价值的一条）

| 报错形态 | 真因 | 对策 |
|---|---|---|
| `torch.OutOfMemoryError` + **`Tried to allocate N MiB`** | 真·显存不足 | 降精度/降 batch/分段/`empty_cache` |
| `torch.AcceleratorError: CUDA error: out of memory`，**没有 `Tried to allocate`** | **不是显存问题**，是 kernel launch 失败被误译（多卡 context / 架构不支持） | 按 UUID 只暴露一张目标卡 |

判别只需一眼：**有没有 `Tried to allocate` 这句话**。没有就别去调显存参数，先修选卡。

## 铁律四：Volta（sm_70）没有 bf16，而且框架会误报

- Volta 只原生支持 FP16 / FP32 / INT8，**没有 BF16 单元**（要 Ampere sm_80 起）。
- **`torch.cuda.is_bf16_supported()` 在 V100 上会返回 `True`（误报）**——它查驱动能力不看架构。2026-10-17 实测：多卡暴露时返回 False，按 UUID 单卡暴露后返回 **True**，但实际 `torch.amp.autocast(..., dtype=bfloat16)` 仍抛 `RuntimeError: Current CUDA Device does not support bfloat16`。
- 结论：**sm_70 及更早，跑 torch 一律 fp32 或 fp16，别信 `is_bf16_supported()`。** 实测 fp32 还比 bf16 快（上游 index-tts issue #785 的 V100 回执一致：bf16 11分40秒 vs fp32 10分13秒）。
