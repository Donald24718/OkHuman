适用：要生成新的家族立绘。**先确认这台有路线要的资产**（REF2V 的 UNET、配套文本编码器、配套 VAE、以及 MiniMaxH3 那组自定义节点）——本机的清单见 `host.md` 的生图资产一节；没有就明确跑不了，去哪台跑见同节对端。路线跑通 2026-11-03。

## 节点图（按类名连；模型文件名照 `host.md` 的名册填）
```
UNETLoader(<REF2V 的 UNET，pruned/fp8 scaled>) → SolAttnV100(默认参数) → BasicGuider
CLIPLoader(<配套视觉语言编码器，fp8-comfyui>, type="minimax")
VAELoader(<配套 video VAE，fp16>)
LoadImage(两张现有母图当 ref) → MiniMaxH3ReferenceToVideo(width=1024,height=1024,length=22,ref_image_size="max")
KSamplerSelect(res_multistep) + BasicScheduler(normal, steps=20, denoise=1.0) + RandomNoise(seed)
→ SamplerCustomAdvanced → VAEDecode → SaveImage → 取序列里的 _00011_.png
```
- 复现某一位就用它当时的 seed（母图名里带 `s<数字>`，见 `host.md` §2）；新生成的一位自己选 seed 并记进 `host.md`。
- prompt 分段照生图能力那条的写法：`subject_definitions` → `summary` → `retention_analysis` → `detailed_description` → `overall_soundscape` → `non_diegetic_music: none`（本仓若尚无该条目，按此描述在各台源语料里找）。
- **`retention_analysis` 里要写**：「只保留家族语言（比例 / 青绿眼 / 立领制服 / 开环三竖纹 / OK 工牌 / 👌 / 纸灯笼 / 扫描线机房 / 画风），凡识别到具体某个人的发型与表情一律以 prompt 为准，不要从参考图抄」——这句是让新人物**有个性**的关键；不写就会从参考图抄成同一个人。
- 身份三处（端口 / 主色 / 发梢语义）怎么改见 `pitfalls.md` §3。
- 耗时与体量（帧数×分辨率）成正比，不是常数；本机这张卡上的实测秒数见 `host.md`。
