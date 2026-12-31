# 一集从旁白到成片（顺序照做，别跳步）

所有脚本用同一个环境变量切集（`HEGEL_W=<该集目录>`；`gen_shots / assemble / cover / subs / edl / synth_narr / cut30 / gen_music` 都已参数化）。工作树根与解释器见本机 `host.md`——**TTS 的 venv 与出图后端的 venv 不是同一个**（见 `theme-pitfalls.md` §TTS）。

1. `narration.txt`（每行 `L<id>|文本`）→ `synth_narr.py`（IndexTTS2，`lang="zh"`，参考音色在脚本里）→ `narration/final/Lxx.wav` + `work/narr_durations.json`
2. `edl.py` → `work/edl.json`（镜头表：`id/src/clip_f/need_f/speed`、旁白 `t0_f/t1_f`、`cover_f/end_f/tail_f/total_f`，以及本集专属字段 `slug / title{series,ep,sub} / music[cue…] / cards{term,person,end}`）
3. `gen_shots.py [镜头号…]` → `clips/shotNN.mp4` + 运动 QC + 抽帧 `frames/shotNN_f{0..3}.jpg`（seed 固定 = 100+n*7；重跑把旧片备份成 `clips/prev_shotNN_*.mp4`）
4. **画面验收（必做，QC 过不等于能用）**：把每条的 4 帧拼成 contact sheet，用内置看图工具看。QC 只测运动量，测不出：构图被转 90°、人形崩坏、跨镜材质不一致、可读文字。（第 2 集，2026-10 实测：16 条里 3 条栽在这里。）重跑前先改 `work/shots.py`（提示词硬坑见出图条目的 prompt-writing 子文档；若本仓尚无该条目，按此描述在各台源语料里找）。
5. 配乐：cue 定义在 `work/submit.py` 的 `MUSIC`（bpm/dur/caption），`gen_music.py H1 H2 …` 只生成缺的。**首尾 cue 沿用上集（系列听觉身份），中段按本集情绪新写两条**；`edl.json.music` 决定顺序，`assemble.py` 等分时间轴 + 1s 交叉淡接。
6. 封面：`cover.py <某条clip> <取帧秒>` → `work/cover.png`（文案从 `edl.json.title` 读）。**首帧即封面**，成片开头不加淡入；这张同时是各平台缩略图。
7. 合成：先建 `<集>/out` 与 `<集>/deliver`（**不建 `out/` 会在最后一步 FAIL**）→ `assemble.py`（封面卡→逐镜硬切+调色→五床音频侧链→两遍 loudnorm −14→烧字幕 → `out/<slug>_v1.mp4`）
8. 30 秒版：`work/cut30.json` 写 `{"pad":0.0,"segs":[[a,b],…]}` → `cut30.py`（段前后各留 0.3s 静音，让 `acrossfade` 吃空白不吃词）
9. 投递：**发哪几家、不发哪几家是主人的指定**（2026-10-27 明令：B 站 + 抖音 + 朋友圈，不发小红书）。各渠道的做法在对应条目里（B 站上传脚本走 cookie 文件；抖音见 `douyin` 的 `video.md`/`reply.md`；朋友圈见 `wechat-moments`；若本仓尚无这些条目，按此描述在各台源语料里找）。上传件参数与落点见本机 `host.md`。

## 第 3 集起生效的做法（2026-10-27 实测）
- **每集独立调色表**：`eN/work/grade.py`（逐条 shot 参数），`assemble.py` 用 `GRADE_FROM=<该文件>` 加载。俯拍/揭示类统一 `blk` 负值压暗降饱和，避免与叙事镜头同亮度时"发飘"。
- **验收脚本 `work/verify.py` 可复用**：ASR 逐句比对 + `ebur128` 响度 + 15 点抽帧拼图。ASR 差异若只是**同音字/标点/英文词转写**（它→他、摘要→摘药、agent→A镇台）＝非缺陷，逐字比对必须按此过滤，否则每集误报 5 处。响度目标 **−14 LUFS**。
- **片尾卡小字会被裁**：一行控制在 ~15 字内；加长版被切掉过右端。烧完必须抽帧看边界。
- **对外文案里的时长数字用实测值**，不写排片预估（写错过两次）。
- **上传件一份通吃多平台**：`-crf 23 -maxrate 3500k -bufsize 7000k -pix_fmt yuv420p -movflags +faststart`（85s 1080p ≈30MB）；需要走 GUI 的渠道另拷一份，落点见本机 `host.md`。
- **镜头淘汰重跑判据**：材质被换（写死 `NOT <原材质>`）、地面变木地板（写 `bare stone, never floorboards`）、俯拍环被平铺。视觉线要跨镜连续时，把关键元素写进相邻两镜。

## 核对对端
工作树、venv、端口、渠道 ID 一律现取，别把另一台的路径抄进正文（两台的 venv 与端口不同）。各台的值记在**那台自己的** `host.md`。
