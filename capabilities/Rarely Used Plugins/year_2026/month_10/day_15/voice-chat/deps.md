## 依赖（2026-10-16 拆分）

| 能力 | 提供方 | 端点 / 协议 | 本插件如何用 |
|---|---|---|---|
| ASR | 条目 `asr`（若本仓尚无该条目，按此描述在各台源语料里找） | OpenAI 兼容 `POST <asr_url>/v1/audio/transcriptions`（asr_url 在 config.json） | `start.sh` 探活，不通则调用其 `start.sh`；`ASR_URL` 在 voice_loop 里 |
| TTS | 条目 `tts`（若本仓尚无该条目，按此描述在各台源语料里找） | `serve.py` 的 stdin 一行文本 → outdir 出 wav（**不是**它的 HTTP 服务） | voice_loop 用 `tts_dir` 定位 `venv/bin/python` + `serve.py`（缺省走向上查找 tts 条目） |
| 声纹门控 | 本插件 `speaker/` | `POST <gate_url>/verify`（gate_url 在 config.json） | 自带，未拆 |

只想单独用识别或合成，不必启动本插件：`asr/transcribe.sh 音频.wav`、`tts/say.sh "文本"`。
本插件停止不会停掉 asr / tts（它们是共享服务，各自 `stop.sh` 管理）。

## 配置（本目录 config.json；键名与必填项以 `config.json.example` 为准，本机值在 config.json / host.md）

路由键的机制：`instances` 每个实例绑一个唤醒词（也是它的“名字”）。喊哪个唤醒词 → 这句话只发给**对应**实例，回复加固定前缀逐个 TTS 播放（“<唤醒词>说：…”）。用法：①一句话内说完（“小K 帮我看看…”）②先只说唤醒词 → 提示音 → 15 秒内说内容（发给该实例）。只配一个实例时唤醒门控自动关闭（你的语音直达，无前缀）。唤醒词要选 ASR 能稳定转写的（“小K”/“小黑” 实测稳；“小欧” 会被听成 “小小”，不可用）。

追加你的声纹样本：`curl "<gate_url>/enroll?wav=/path/新录音.wav"`（门控运行中；样本存 `speaker/enrollments/`，已注册名册见 host.md）。

## Python 依赖（venv/；版本与取法见 host.md）

包清单的完备性以**代码 import 面**（本节）为准，不以清单本身为准：`voice_loop.py` → `requests`（主循环硬依赖）；`speaker/` 声纹门控（不含 vendored speakerlab）→ `numpy`、`torch`（kaldi_fbank 纯 python 无额外依赖）；`okh_auth.py` / `webui.py` → 仅标准库。

venv 建好后必须把 import 面跑一遍（判据）——2026-12-27 主审/复核真跑照出「清单看着齐、import 才暴露」的坑：voice_loop 首跑缺 `requests`，功能层清单里 grep 不到它：
`venv/bin/python -c "import requests, numpy, torch"`

## 目录

| 路径 | 内容 |
|---|---|
| `voice_loop.py` | 主循环：麦克风→VAD→声纹→ASR→OkHuman→TTS→喇叭 |
| `speaker/speaker_server.py` | 声纹门控服务 (CAM++) |
| `speaker/kaldi_fbank.py` | vendor 的纯 python Kaldi fbank（去 torchaudio 依赖） |
| `speaker/speakerlab/` | vendor 的 speakerlab（CAM++ 模型实现） |
| `okh_auth.py` / `test_okh_auth.py` | 实例令牌现取（Bearer）与测试 |
| ~~asr/~~ | 已拆到条目 `asr`（llama-server CPU build + Qwen3-ASR-0.6B） |
| ~~kokoro_serve.py~~ | 已拆到条目 `tts/serve.py`（stdin 管道协议不变） |
| ~~kokoro_venv/~~ | 已拆到条目 `tts/venv`（torch cpu + misaki + phonemizer） |
| `venv/` | 本条目统一环境（import 面见上一节；取法见 host.md） |
| `speaker/enrollments/` | 本机声纹注册（不进 git，名册见 host.md） |
| `speaker/models/` | CAM++ 权重（不进 git，取法见 host.md） |

## 解耦契约自检

- [x] 不 import OkHuman 任何模块（纯 Python，OkHuman 只在运行时作为 HTTP 服务存在）
- [x] 独立进程（门控 / ASR / TTS / 主循环各是独立进程），生命周期由 start/stop.sh 管
- [x] 配置自管（本目录 config.json），数据自管（临时 wav 落 /tmp/voice_loop_tts，声纹 enrollments 在本目录）
- [x] 独立可跑：`cd <本条目目录> && ./start.sh`，不需要 OkHuman 源码树任何文件
