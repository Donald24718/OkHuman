# IndexTTS-2.5 — 零样本音色克隆（本条目之外的第二套 TTS）

> 模型与本插件无关（本机的 index-tts 仓库，路径在本条目 config.json `indextts_root`）；但**默认音色 `voices/` 与入口脚本 `clone_say.py` 就在本插件里**。
> 2026-10-25 实测验证：接口、耗时、显存、输出规格、以及一个会静默出乱语的坑。

## 在哪 / 是什么

本机的 index-tts 仓库（独立 repo + 自带 `.venv`，与 OkHuman 无耦合）；路径在 config.json `indextts_root`（本机的实际路径见本目录 host.md）。
权重在 `checkpoints/`：`gpt.pth` 3.3G、`codec.pth` 607M、`s2mel.pth` 415M、`qwen0.6bemo4-merge/`（情感模型）。
`config.yaml` 里 `version: 2.5`。辅助模型（w2v-bert-2.0、semantic_codec、campplus、bigvgan）需齐备于 `checkpoints/hf_cache/` 才能离线跑（本机的 index-tts 仓库是否齐备见本目录 host.md；核对法：该目录下四个模型目录非空）。

能力：给一段参考音频即可零样本克隆音色；中/英/日/西/阿；情感（参考音频或文本描述）、语速（`duration_factor`）、拼音/CMU/假名发音控制。
GPU 上最快；**CPU 也能跑**（2026-10-25 实测，见下表），只是慢约 4 倍。与 Kokoro 的根本差别是：Kokoro 是亚秒级轻量，IndexTTS 模型大、加载 20 多秒。

## 坑（先读这条，否则会拿到乱语）

repo 里有**两个同名 `IndexTTS2` 类**，选错不报错、只出乱语：

| import | 对应模型 | 精度参数 | tokenizer |
|---|---|---|---|
| `indextts.infer_v2_5` | **2.5（这套权重）** | 只有 `use_bf16` | `multilingual_zh_ja_yue_char_del.tiktoken` |
| `indextts.infer_v2` | 2.0 | `use_fp16` | `checkpoints/bpe.model`（SentencePiece） |

2026-10-25 实测：用 2.5 权重 + `infer_v2`（2.0 类）能加载、能出音频，但**内容完全不对**
（输入"今天天气不错，我们出去走走" → ASR 回读"嗯，是的，是的，嗯"）。
`webui.py --version 2.5` 会自动 import `infer_v2_5`，所以 webui 是对的；**自己写脚本必须显式 `from indextts.infer_v2_5 import IndexTTS2`**。（`checkpoints/bpe.model` 是 2026-10-25 为让 2.0 那条路能加载补进来的，跑 2.5 不需要它；它的存在正是这个坑能"静默通过"的原因。）

**长文本起步糊音（2026-11-20）**：文本以短促短语开头（「夜深了」）→ **第一个词会被念坏**（ASR 读成「别声了」）。要确认这是模型不是 ASR：换 VAD 分块重转 + 把开头单独切 4 秒重转，三次一致才算。解法＝首句换成长一点的结实短语（改成「机房里只有风扇在响，夜已经很深了」→ 一次通过）。**鼻音会被念错（2026-12-07）**：「具身」念成 jùshēng（ASR 转成「巨声」）。分清是模型还是 ASR：另合成一条对照 wav「这种声音很响，但他的身体很好。」，ASR 全对 → 是模型真念错。修法＝**文本里内联拼音 `具shen1`**（走 `TextNormalizer.PINYIN_TONE_PATTERN`），字幕与逐字对齐文本仍写汉字（音节数不变）。代价＝那半句读得略用力、更容易在句中插停顿。**整块太长也会在句中插停顿**（62 字一块，「再生产」中间被念出一拍）→ 下游按能量包络做逐字对齐就会「分段/配字无解」；只在标点处切、块长 ≤40 字就稳。同类：短句尾接单字会多插一个音节（「把该说的留下」→「留一下」），改成两音节（「要说的留下」）即正常。

## 跑法：默认入口 `clone_say.py`（在本插件里）

```bash
<index-tts 自带 venv>/bin/python clone_say.py "要说的话" out.wav        # 默认：参考=小k、lang=zh、device=cpu
<index-tts 自带 venv>/bin/python clone_say.py "文本" out.wav --ref 别的名字 --device cuda:0
# 加音色＝放 voices/<名字>.wav，之后 --ref <名字>；跨机/挪位置用 INDEXTTS_ROOT=<仓库根> 覆盖
```

仓库根从环境变量 `INDEXTTS_ROOT` 或本条目 config.json 的 `indextts_root` 来（两处都没有时明确报错退出 4）。

**音色表（不指定 `--ref` 就用默认音色「小k」——`clone_say.py` 的 `--ref` 默认值）**

`voices/` 目录是每机自有的（不进 git）：音色清单（名字/规格/来源/md5/实测日期）见本目录 host.md。
加音色＝放 `voices/<名字>.wav`，之后 `--ref <名字>`。

自己写脚本时必须守的（脚本已封装）：`from indextts.infer_v2_5 import IndexTTS2`；`lang` 是必填位置参数；`cfg_path`/`model_dir` 是相对路径 → 必须 `chdir` 到仓库根并把仓库根进 `sys.path`（否则 `ModuleNotFoundError: indextts`）；无 bf16 支持的卡 → `use_bf16=False`（`clone_say.py` 已写死；本机的卡支不支持见 host.md）；用 GPU 按 UUID 锁单卡（见条目 `multi-gpu-torch`），用完停。图形界面：`<venv>/python webui.py --version 2.5 --port <空闲端口>`（无 bf16 支持的卡上 `--fp16` 退回 fp32，别加）；另有 `indextts/cli_v2.py`。

## 实测（2026-10-25，按 UUID 单卡暴露，fp32）

| 项 | 值 |
|---|---|
| 模型加载 | 26.9 s |
| 常驻显存 | 6.47 GiB allocated / 6.6 GiB reserved（合成后 6.71 / 7.58） |
| 14 字句 | 合成 4.8 s → 音频 2.79 s |
| 44 字句 | 合成 7.7 s → 音频 7.34 s |
| 输出 | 22050 Hz 单声道 wav |
| 参考音频 | 3.83 s（用本条目 Kokoro 现合成的样本当参考）→ 零样本克隆成立 |
| 内容校验 | ASR 回读与输入文本一致（ASR 服务来自条目 `asr`；若本仓尚无该条目，按此描述在各台源语料里找） |

同一脚本改 `device="cpu"`（44 线程，2026-10-25）：

| 项 | 值 |
|---|---|
| 模型加载 | 23.6 s（**和 GPU 差不多**，瓶颈在读权重不在算） |
| 14 字句 | 合成 **20.1 s** → 音频 2.75 s |
| 44 字句 | 合成 **39.6 s** → 音频 7.19 s |
| 155 字多句 | 合成 131–149 s → 音频 **25.1–25.8 s**（两次，2026-11-20） |
| 相对 GPU | 慢约 4 倍（GPU 侧 4.8 s / 7.7 s）；RTF 5.1–7.3（比实时慢 5~7 倍） |
| 内容校验 | ASR 回读与 GPU 版逐字一致 |

`device="cpu"` 时代码会把 `use_bf16` 强制置 False（`infer_v2_5.py:97`），不用自己管精度。
卡被本机别的服务占着、或者只是离线批量出几条音，走 CPU 完全可行；要即时回话就别走它。

显存差异的来源是 `use_qwen_emo`：2.5 默认 **False**（6.5 GiB），2.0 的类默认 **True**（实测多到 8.2 GiB）。

## 什么时候用它，什么时候用 Kokoro

| | Kokoro（本插件，端口在 config.json） | IndexTTS-2.5 |
|---|---|---|
| 音色 | 固定（默认值见 config.json） | **任意参考音频克隆** |
| 资源 | CPU 就够（RTF≈0.35） | GPU 一张（6.5 GiB）或 CPU 都行；加载 20+ s |
| 首句延迟 | 亚秒级 | 加载 24~27 s + 每句数秒（GPU）/ 二十到四十秒（CPU） |
| 情感/语速控制 | 无 | 有（参考音频 / 文本 / `duration_factor`） |
| 适合 | 朗读、播报、快速出音 | 要"某个人的声音"、要情绪 |

要克隆音色才起它；只是念文本用本插件。用 GPU 时用完记得停进程（本机的卡占用与分配见 host.md）；不急着出音就直接 `device="cpu"`，不占卡。
多卡/显存/精度的通用坑见条目 `multi-gpu-torch`。

## 选参考音频（自估基频不可作判据）

### 性别判定：用现成分类器，别用自估基频（2026-11-06 实测）
- 模型：本机已放好现成分类器（上游 JaesungHuh/voice-gender-classifier，ECAPA-TDNN 20.8M，VoxCeleb2 微调，MIT）；本机部署路径与跑法见本目录 host.md。CPU 跑，10 条音频含加载约 3 秒（每条 ~0.1 s）。
- 调用（**不要直接喂非 16k 的文件给它自带的 quick_check.py**，那条重采样会升成 float64，报 `expected scalar type Double but found Float`；正确做法是自己先转）：
  `ffmpeg -i x.wav -f f32le -ac 1 -ar 16000 - ` → `np.frombuffer(...,dtype=np.float32)` → `torch.from_numpy` → `softmax`，判 `p[1]>p[0]`。
- 真值集（靠朗读者身份与主人耳朵确认）：**13/13 正确，置信 97–99.8%**；含 TTS 合成成品、2.1 s 短句、老年男声（单田芳）。3 秒切片方向稳定（最低 90.9%）。混合两个说话人时置信降到 84%（可当"音频不干净"的信号）。曾据此纠出一张被当女声用的男声参考（判 male 99.2%）。
- 用法（2026-11-06 主人定）：**默认以本分类器定案，不找主人听**。置信 ≥0.9 就写入音色表继续往下做。
- 边界与升级条件（这才需要人工）：模型在 VoxCeleb（全英文）训练，`RESULTS.md` 记录中文 AIShell 86–91% 且**有男声被高置信误判为女声**；因此只在三种情况下升级——置信 <0.9、不同窗口结论相反、或与**已知来源身份**冲突。升级先切片复测（3 秒窗方向稳定），仍冲突才请主人听一次。来源身份仍写进音色表当佐证，但不是必需的人工步骤。
- 实测结案例（2026-11-06）：`候选女声A_北京春节_7s.mp3` → male 99.8%，已改名 `已判男声_北京春节_7s.mp3`（没有找主人听）；两部片实际用的女声参考 `BV1effiYLEFJ` → female 99.4–99.5% ✓。
- **参考的电平会被模型带进输出（2026-11-27 实测）**：参考峰值贴顶 → 输出整体也贴顶，而 `indextts/infer_v2_5.py` 在写文件前 `wav = torch.clamp(32767*wav, -32767, 32767)` **硬削顶**，浮点原值拿不回、事后修不回（听感＝持续"炸/挤"而不是咔哒：差分离群点 0）。做法＝把参考**只降电平、不动动态**归一到 **−12 dBFS** 再 `--ref`。同一文本、同一参考内容的对照：参考峰 −1.5 dBFS → 输出 crest 9.3 dB / 2.34% 样点在 −3 dBFS 以上 / 51 段平顶；参考峰 −12 dBFS → 输出 **crest 15.1 dB / 0.02% / 0 段**。 判据：平顶段＝连续 abs(x)≥0.985 的样点（>0 就有数字削顶）；crest＝峰/RMS，正常录音 ≥12 dB，被限幅过的 TTS 成品 ~9 dB。修顶（段外样点插值）只修得了孤立平顶，救不了大范围饱和；线性归一不改波形形状，所以确认无平顶后再归一到 −1.5 dBFS 不会重新炸。**参考也会把语速带进输出**（快参考→出音快），要慢就用 `clone_say.py --rate <duration_factor>`（默认 1.0；范围 0.5–2.0）。2026-11-27 实测：27 音节压在 5.0s（185ms/字）时虚词「这」真声只剩 20ms（2 帧），hand2 项目 `align.py` 的「每段含 ≥60ms 音节核」直接配不出嘴（项目落点见本目录 host.md）；`--rate 1.15` → 5.735s，26/26 单元都有可见开合，crest 14.3 dB 仍不削顶。 **字母词按原样小写喂就行**（2026-11-30 实测）：文本写 `ai` → 输出真读成 /eɪ aɪ/（ASR 转写回「AI」；逐字表里 `ai` 是一个单元、拿到 0.26s 实区间），不必改成大写。hand2 项目 `alignsay.py` 的音节表 `SYL` 键同样是**小写**（`ai`=2、`agent`=2、`k`=1），写大写反而匹配不上；未登记的英文词必须补进这张表（按字母数猜会错）。
- 它**不回答**"两个角色音色是否太像"——那仍用 IndexTTS 说话人嵌入两两余弦（>0.5 判太接近）。

## 核对对端

对端的 index-tts 仓库、分类器、卡占用，以及 2026-11-06 那次跨机验证的细节（含 Python 3.11 的搬法），
见本目录 host.md 的「对端」节；对端现状以它自己的 host.md 为准。跨机通用规则（不绑机器）：

- **`indextts` 不是 pip 装的包**，是靠仓库根在 `sys.path` 里 import 的 → 跨机跑必须 `PYTHONPATH=<仓库根>`（或脚本里 `sys.path.insert`）。
  把脚本放在 `/tmp` 跑会 `ModuleNotFoundError: No module named 'indextts'`（`sys.path[0]` 变成 `/tmp`）。
- 对端 Python 版本对不上（如只有 3.12 而它要 3.11）时：搬 uv 自带的独立 CPython 到对端同路径，
  再改 `.venv/pyvenv.cfg` 的 `home=` 与 `.venv/bin/python*` 符号链接（2026-11-06 实测可行，细节见 host.md）。
