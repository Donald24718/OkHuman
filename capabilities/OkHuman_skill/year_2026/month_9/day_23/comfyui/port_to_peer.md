# 跨机使用 / 移植 ComfyUI（2026-11-04 / 11-06 实测，.2 ↔ .3）

## 一、两台机器的事实

参数事实（两台的 ComfyUI 目录、python/torch 版本、端口、卡数与占用、模型清单、ssh 别名）**照本条目 `host.md` §1/§2 填，别猜**（2026-11-04 现取；现状以各机自己 host.md 为准）。要点：

- **谁是执行机都一样**：两台互为对等（.3 也能当发起端）。
- 执行前先确认哪张卡空着：`lan-ssh` 条目 `remctl.sh matrix`（若本仓尚无该条目，按此描述在各台源语料里找）；单元名与端口住户见各机 host.md（字段契约见 `host-crash-autostart/service-map.md`）。

## 二、在对端跑之前必须先腾一张卡

**先查谁占着那张卡，再决定停哪个**（别照清单顺手停）：`remctl.sh matrix <别名>` 或 `remctl.sh owns <端口> <别名>` 列出每张卡的显存归属单元。2026-11-06 停错了单元（停的与要腾的卡不是同一张）→ 白等一轮。

- 报错 `aimdo: VRAM grow failed 1.55GB` 的真因通常就是**目标卡被别的单元占着**，不是显存参数问题；
  `--lowvram` 在默认 dynamic VRAM 下**不起作用**，别拿它当解法。
- 要停的若是 **root 跑的 system 单元**（.3 的 LLM 后端是，.2 的是 user 单元——以各机 host.md 为准）：
  `pkill` 打不到（报「不允许的操作」），必须 `sudo systemctl stop|start <单元>`。代价：那个实例这段时间没有 LLM。

```
sudo systemctl stop <占卡服务的单元>      # 单元名与卡占用见 host.md
```

跑完复位并**验收**（不是"start 了就算"）：`systemctl is-active` + 在对端**本地** curl 后端端口
`/v1/models` = **200**；再从对端本地探实例 `/health` = 200（实际端口见 host.md）。
局域网探后端端口得 000 属正常——它只绑 127.0.0.1。

## 三、移植流程（2026-11-04 实测约 25 分钟，不下载模型）

1. **同步代码**：`rsync -a --exclude='/venv' --exclude='/models' --exclude='/input' --exclude='/output' src/ <别名>:DST/`
   —— **排除必须带前导 `/` 锚定**。不锚定的 `--exclude models` 会把 `comfy/ldm/models` 这类**代码目录**也排除掉，
   症状：启动时 `ModuleNotFoundError: No module named 'comfy.ldm.models'`。
2. **模型用 `rsync -aL`**：源机模型文件是符号链接，不解引用过去全是断链（断链数 0 验证过）。
3. **venv 别在对面 pip 装**（对面到 pypi 带宽 2026-11-04 实测只有 0.1–0.45 MB/s）。直接
   `rsync -a venv/lib/python3.12/site-packages/ <别名>:DST/venv/lib/python3.12/site-packages/`
   —— 两边同为 x86_64 + Python 3.12 + sm_70 卡 → 可直接用，8.3G 局域网 **35 秒**（对比 pip 装 40+ 分钟）。
4. **对面要装的系统包**：`python3.12-venv`（建 venv 要 ensurepip）、**`python3.12-dev`**
   —— 后者是硬坑：H3 的文本编码器路径会在运行期 JIT 编译 `cuda_utils.c`，缺 `Python.h` 会在 `MiniMaxH3ReferenceToVideo` 节点报
   `subprocess.CalledProcessError`（完整原因是 `fatal error: Python.h`，被截断很容易看漏）。
5. **`SolAttnV100` 的 `.so` 不用重编**：它绑 cp312 + torch 2.13.0 + sm70，对面 python/torch 同版本就直接可用。
   注意：单独 `import` 那个 `.so` 会报 `libc10.so: cannot open shared object` —— **那是测试写法错**，先 `import torch` 再 import 就通过。
6. **冒烟测试**（先别上正式尺寸）：`ReferenceToVideo` 512×512、`length=22`、`steps=8` → 2026-11-04 实测 **13 秒出 22 帧**，
   峰值显存 ~11.5G（16G 卡够用）。通过再跑正式尺寸。
7. **复位**：停掉 ComfyUI，把停掉的 LLM 后端 `start` 回来并按第二节验收。

## 四、跨机执行命令的两个坑

- `ssh <别名> 'pkill -f "…<端口>"'` 会**匹配到正在执行它的远端 shell 自己**，把 ssh 会话杀掉（表现：`exit 255`）。
  用 `p=$(pgrep -f "[m]ain.py.*<端口>"); [ -n "$p" ] && kill -TERM $p`。
- 远端要常驻的进程用**脚本文件 + 三件套脱离**：`setsid bash /tmp/x.sh >/tmp/x.log 2>&1 < /dev/null &`；
  直接在 `ssh '…&'` 里起，ssh 一断进程就没了。

## 五、两台并行渲染（2026-11-06，《尸变》《查牙山洞》30 镜实测）

- **开跑前先确认远端也有脚本与 json**，不只是工作流 json：两次漏拷 `gen_shots.py` / `shots.json`，对面空转 25 分钟。
  `remctl.sh pre <别名> <远端路径…>` 就是查这个。
- **产物按 mtime 从两台收**，别指望某个目录是全集：base 在 `output/shot`，续接段在 `output/ext`（前缀 `Sxx_xN`）。
- **跨机拼同一镜头的续接段要反向 rsync base**：A 机渲的 base，B 机续接时必须先有它。
- **同时跑的实例越多单段越慢**（多实例从主机内存流权重互相拖）：实测单段 400 s → 1300 s。三线并行的收益要先减掉这一项。
