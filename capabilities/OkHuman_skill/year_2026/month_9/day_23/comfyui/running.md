# ComfyUI 本机：起服务、节点、模型、API、交付

> 下文 `<comfy_root>`、`<host>`、`<port>`、`<card>`、`<log_file>` 都取自本目录 `config.json`（不进 git，实际值见 `host.md`）。单元名推导为 `comfyui-<port>`。

## 一、启动（照抄，别改）

```bash
C="<comfy_root>"
# 先查型号再用！别把 H3 钉到亮机卡（卡表见 host.md）
nvidia-smi --query-gpu=index,name,memory.total --format=csv
systemd-run --user --unit=comfyui-<port> --collect \
  --working-directory="$C" --setenv=CUDA_DEVICE_ORDER=PCI_BUS_ID --setenv=CUDA_VISIBLE_DEVICES=<card> \
  --property=StandardOutput=append:<log_file> --property=StandardError=append:<log_file> \
  "$C/venv/bin/python" main.py --listen <host> --port <port> --disable-comfy-compiler --cache-lru 40
```

- `CUDA_DEVICE_ORDER=PCI_BUS_ID` **必带**：不带时 CUDA 枚举 ≠ nvidia-smi index，会挑到被占的卡（2026-10-05 实锤：只给卡号时落到别的卡上，文本编码节点直接 `RuntimeError: VRAM grow failed`）。
- `--disable-comfy-compiler` **必带**：不带时 aimdo 内存预取对 FP16Safe 报 `aimdo memory compile error`，采样第一步即挂（2026-09-30 实测）。
- 钉哪张卡是 `config.json` 的事（卡分配与占用见 `host.md`；H3 跑起来那张卡常驻近满，同一批不能再塞第二个模型）。起完核对：`ss -ltnp` 按端口取 pid，`readlink /proc/<pid>/cwd` 应是 ComfyUI 目录；`nvidia-smi --query-compute-apps=gpu_uuid,pid,used_memory` 核对 uuid 对上钉的卡。
- **别用裸 `setsid … &`**：它只换会话不换 cgroup，会挂在调用方（bash 工具或临时单元）的单元里被连坐杀掉；`--unit=comfyui-<port>` 才独立。**可执行路径必须绝对**——systemd 不解析 `./venv/bin/python`（报 `Failed to find executable`）。不在 gpu-window 名册里登记的实例（比如监听地址写错的那类）只能按 pid 操作。
- 改管线/加节点后要**重启**才生效。停：确认 queue 空 → `kill -TERM`。

## 二、sm_70 卡加速：只有 SolAttnV100（~7.5×）

（本机卡型号见 `host.md`。）工作流里挂在 UNETLoader 与 Guider 之间：

```
UNETLoader(minimax_h3_fl2va_pruned_fp8_scaled) → SolAttnV100 → BasicGuider / BasicScheduler
SolAttnV100: fp16_safe=true, tau=0.75, start_percent=0.2, end_percent=0.9,
             min_tokens=1024, dense_blocks="0-1,-1", h3_prefix_tokens=1024, topk_blocks=32
```

参数用默认（`h3_prefix_tokens` 别改成 ≈S，末尾帧会崩）。生效标志（日志）：
`[SolAttn][V.1.1.1] active: ...`。实测（2026-09-30）960×544×124 帧 20 步 ~28 s/步（裸跑 ~210 s/步）。

**别试这些，sm_70（Volta）卡上全部无效**：
- `--use-sage-attention`：sageattention 只编了 sm_89 内核 → 报 `Unsupported CUDA architecture: sm70` 后静默退回 pytorch。
- `--enable-triton-backend`：H3 的 fp8 路径报 `fp8e4nv not supported in this architecture`（Volta 只有 fp8e4b15/fp8e5）。comfy_kitchen 0.2.35 不带开关时 triton 也显示 `disabled:False`，仍会撞这个错 → 需要时显式 `--disable-triton-backend`。
- comfy-kitchen cuda 后端：被 `torch.version.cuda < 13` 硬禁（本机 torch 版本见 `host.md`）。
- 4 步蒸馏（turbo_4step LoRA / SLAV100）：主人明确不用。

## 三、模型名（本机现存清单在 `host.md`；写错就报缺模型）

- **bf16 两版 2026-10-24 已删**（软链接与实体都没了，各 38G）→ 想做 fp8 vs bf16 对比必须重新下载 80G；int8 与 Qwen-Image-2.1 同日删净（历史见 `host.md`）。
- fp8_scaled 在 sm_70 卡走 emulated ops（日志 `emulated ops: ... float8_e4m3fn`）：省显存/磁盘，不省算力。
- 实测（2026-10-24，fp8 + SolAttnV100，960×544×124 帧 20 步）：**26.9 s/it，全程 573 s**；736×416×60 帧：**7.62 s/it**。

## 四、路径

- 输出：`<comfy_root>/output/<filename_prefix>`
- **LoadImage 只认 `<comfy_root>/input/` 里的 basename** → 外部图先拷进去（用 output 路径会 400 "Invalid image file"）。

## 五、API 三步

```python
pid = json.loads(urllib.request.urlopen(urllib.request.Request(
    "http://<host>:<port>/prompt",
    data=json.dumps({"prompt": graph, "client_id": "x"}).encode(),
    headers={"Content-Type": "application/json"})).read())["prompt_id"]
# node_errors 非空 = 校验失败，读 body 定位缺哪个字段
json.loads(urllib.request.urlopen(f"http://<host>:<port>/history/{pid}").read())   # 进度/结果
# outputs[node]["videos"|"images"|"audios"] → filename/subfolder
```
`GET /object_info/<Node>` 查节点签名，**别猜参数**。（本机装了哪些节点见 `host.md`。）

必踩的五条：① `SaveVideo` 必须给 `codec`（如 `"auto"`），否则跑完 30 min 才崩；
①b **`SaveVideo` 的 `format` 也必须给，且合法 key 是 `"auto"`**（不是 `video/h264-mp4`——传错值会被
   dynamic combo 静默丢掉，报 `SaveVideo.execute() missing 1 required positional argument: 'format'`，
   而且是**采样全跑完之后**才报；改一个字段重提交，前面节点命中 LRU 缓存，1.8 s 出片）；
①c **纯文生视频（T2V）**：若本 build 没有本地 T2V 节点（本机节点清单见 `host.md`；云端
   `ComfyCloudMiniMaxH3TextToVideoNode` 不算），用 `MiniMaxH3ImageToVideo` **不传 first_frame/last_frame**
   即是 T2V（两者都是 optional）；
② `MiniMaxH3ImageToVideo`/`ReferenceToVideo` 的 **LATENT 是输出 [1]**，[0] 是 CONDITIONING；
③ 队列空 ≠ 失败（history 落盘有几秒延迟），宽限 90 s 再判死；
④ 官方 workflow JSON 是 UI 格式（`nodes[]`），API 提交要展开成 `{node_id:{class_type,inputs}}`。

## 九、交付

QQ 桥单文件 **4.5 MB 上限**：超了先压（视频 `-b:v 570k -b:a 128k`；音频 `-b:a 160k`），原片留盘；
投递入口与类型映射见 `qq-channel` 条目 README（若本仓尚无该条目，按此描述在各台源语料里找），
投递命令形如 `okhuman-qq-bridge attach <文件>`。

- **显存纪律**：H3 跑起来那张卡常驻近满（实测值见 `host.md`），**同一批里不能再往那张卡塞第二个模型**
  （Music3 必须排在视频批之后）。
- **渲染前先让卡**：占卡的是哪个服务见 `host.md`；让卡走 `gpu-window` 条目（`yield <占卡服务> --cmd <渲染>`，
  成功即自动换回）。换回若走 `resume` 失败（部分 kvmem-ninfer 后端不支持 checkpoint 还原，判据见
  `gpu-window` 条目；2026-11-14 本机旧 build 必失败、2026-12-26 新 build 实测可用，以它 host.md 现取为准），
  只能 `systemctl --user restart <该服务单元>`（装载约 1 分钟），且**先停占卡的 comfyui 单元再 restart**，
  否则它起不来、停在 failed。
