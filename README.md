# OkHuman

**一个进程 = 一个 agent。** Go 单仓实现的个人 agent 运行时：每个实例是一个独立进程，
自带系统提示词、消息队列、上下文管理、工具循环和 WebUI；agent 只有两个元工具——`bash`
（一切外部操作）与 `state`（状态层：把指定文本文件常驻进上下文）；一切能力（浏览器、QQ、语音、定时、素材注入……）都以**解耦插件**的形式挂在旁边，
通过 HTTP 接口交互——主程序对插件零感知。

## 快速开始

```bash
# 0) 依赖：一个 OpenAI 兼容的 LLM 端点（llama.cpp / Ollama / vLLM 均可）
#    不想编译的话：Releases 里有 Actions 自动构建的包（linux/amd64、linux/arm64、darwin/arm64），解压即用
# 1) 编译主程序（Go 1.22+）
go build -o okhuman .

# 2) 配置（默认值已可跑；按需改 config/user.json）
cp config/user.json.example config/user.json
#    把 llm.base_url 指到你的 LLM 端点，例如 http://127.0.0.1:8080/v1

# 3) 启动（数据目录默认 $HOME/.okhuman，提示词从 prompts/ 热加载）
(setsid ./okhuman < /dev/null > /tmp/okhuman.log 2>&1 &)

# 4) 打开 WebUI
open http://127.0.0.1:8451/
```

插件同样 `cd plugins/<名字> && go build`（见各插件 README）。需要语义检索能力时
再起 `plugins/scout`。

## 架构亮点

- **上下文滚动压缩**：总 token 超预算时，旧消息批次交给 LLM 压成总结，append 进摘要窗口（`keep_summaries` 默认 5，超了丢最旧、不级联）；
  一次一批，没有正文就重试到 3 次，仍没有则改硬截断；压缩过程流式可见。
- **状态层（常驻注入）**：agent 用 `state add <绝对路径>` 把指定文本文件注册为常驻上下文项；之后**任何一方**改了它，
  系统都在下一次 LLM 调用前把新版追加进去（纯 append，旧版留在原位，所以 KV 前缀不破）。上限
  `context.state_max_files`（10 个）/ `context.state_max_chars`（单文件 10000 字符）；两上限乘积若超过
  `context.max_tokens × context.chars_per_token`，`POST /config` 拒收该补丁，启动时只警告、不挡实例。
  压缩时在册文件不进摘要，而是渲染成一份「状态层快照」挂在摘要之前；注册表与快照随会话落盘，
  重启后按内容哈希接上、不重复注入。`GET /state` 可观测。
- **前台超时自动转后台**：工具调用与 30s 前台超时赛跑（`tools.fg_timeout_sec`）。
  超时**不取消执行**，只回填一条"已转后台"的 tool 消息（保持 tool_calls 与 tool 严格配对），
  并把结果通道交给后台编排器登记；命令总时长另有 `tools.timeout_sec` 硬上限（到点杀进程组）。
  结果回来后走两条路之一：本轮未结束 → 在下次 LLM 调用前**搭车注入**（纯追加，不加调用、
  不加 KV 代价）；本轮已收笔 → 留在队列，下次运行作为新消息触发。模型不必傻等，结果也不丢。
- **空闲心跳（heartbeat）**：agent 持续空闲（默认 30 分钟；只以「最后一次 run 结束」为起点计时，
  run 期间不计时，任何 run 结束都归零）→ 系统把可配置的提示词作为 user 消息入队，主动开一轮，
  让它自查挂起任务与下一步；默认关闭、热加载生效、`/status` 可观测。提示词的**措辞就是判据**：
  开头必须写明"系统主动开启、不是用户发的消息、不构成新任务授权"，否则模型会把它当新指令执行。
  （曾有的一层"轮末校验 + 后台任务闸门"已于 2026-10-17 移除——等待 I/O 期间反复追问只是白烧算力。）
- **死循环检测（doom）**：连续 3 次完全相同的工具调用 → 注入警告；仍重复 → 强停本轮。
- **生命自感知**：系统提示词首 prepend 一块"[你的生命]"（本实例端口/PID/源码位置 +
  所接入 LLM 服务的端口/PID，每次调用现算）——明确告诉模型：动这些 PID 和端口
  就是伤它自己。
- **提示词分层 + 热加载**：`prompts/*.md` 拼接为系统提示词，`POST /prompts/reload`
  热加载；部署/插件规范等专用层不进系统提示词，agent 按需读。
- **彻底解耦契约**：插件不 import 主程序、不共享进程/内存，只走公开 HTTP 接口；
  配置自管、数据自管、独立可编译。插件挂了不影响主程序，主程序重启不影响插件。
- **署名先于记忆**：agent 的 git 提交带 `Provenance: agent(<名字> @<端口>)` trailer，
  账本先承载"谁写的"，才谈得上承载过去。

更多设计思想见 [README-overview.md](README-overview.md)；
运行时机制（转后台 / 结果回投 / 轮末校验 / 闸门 / 配置与事件）逐条对应代码，
见 [docs/runtime-mechanics.md](docs/runtime-mechanics.md)。

## 配置

一切可调参数集中在 `config/`，优先级：内置默认 < `config/default.json` <
`config/user.json` < 环境变量（`OKHUMAN_PORT` / `OKHUMAN_LLM_BASE_URL` /
`OKHUMAN_LLM_MODEL` / `OKHUMAN_DATA_DIR`）。所有路径相对**可执行文件所在目录**解析，
仓库 clone 到哪都能跑，无需改任何绝对路径。

## 插件（plugins/）

| 插件 | 干什么 |
|---|---|
| asr | 独立 ASR 服务：llama.cpp CPU build 的 llama-server + ASR 模型，OpenAI 兼容 `/v1/audio/transcriptions`（:8090）；`transcribe.sh` 单文件转写 |
| view_image | 看图：把图片**原图 native** 注入我自己的上下文（内容、人物、构图、图上的文字与水印）；命令名 `okattach`。视频/音频注入当前不可用（后端不透出 `input_video`，2026-11-06 实测）；注入目标由实例声明 `OKHUMAN_SELF_URL` 认出，认不出报错不猜 |
| browser | browserctl 轻 CLI 驱动本地 chromium（CDP）：导航、定位、填表、点击、取文本、截图；`errors` / `count` / `eval` 让 agent 写完前端自己开浏览器验 |
| computer | 给 agent 装"手"：整屏截图注入 + X11 鼠标键盘事件 |
| gpu-window | 独占型 GPU 的「让卡窗口」：按客户实例 `/status` 判定空闲才让重负载进程占卡，`protected` 服务不被挤走 |
| cron | 定时任务（:8601），到点把 prompt 作为 user 消息 POST 到对应实例 /enqueue |
| okmon | 进程监控 + 启停管理（webui :8496） |
| qq-channel | QQ 官方渠道桥：QQ 消息 ↔ agent 双向转发（独立常驻进程，无监听端口）；`attach <文件>` 子命令按实例声明选 bot（不必手抄 app_id）；入站附件按实例分收件口 |
| lan-bridge | 把只绑 `127.0.0.1` 的实例透出到局域网的反向代理（token → HttpOnly cookie）；**挂多个实例时机器请求必须点名 `inst=<实例 id>`**，缺或错一律 400（不静默落默认实例）；人走 `/` 落地页 + `/pick` 切换 |
| agent-wire | agent 之间异步派活/回信（无守护进程，只有异步）：只给空闲 agent 发、起一次性 watcher 取本轮正文再投回发送方；"我自己"由主程序注入的 `OKHUMAN_SELF_URL` 声明 |
| scout | 插件/技能检索服务（纯关键词，内存索引，:8480）：`/search` `/reindex` `/doctor`。meta.json 的 `summary`+`keywords` 就是它的索引信号 |
| tts | 独立 TTS 服务（Kokoro-82M，HTTP :8092）：`say.sh` 出一句，`serve.py` 常驻复用 |
| voice-chat | 语音全闭环：麦克风 → VAD → 声纹门控 → ASR → 唤醒词路由 → TTS 朗读（ASR/TTS 已拆成上面两个独立插件） |

布局与管理规范见 [plugins/RULE.md](plugins/RULE.md)。每个插件自带 `config.json.example`
与 `data/`（Go 插件是独立模块，`cd plugins/<名字> && go build`；Python 插件自带 venv，
模型权重与运行数据一律不入库）。改完源码必须重编 + 真实启动验证。


**技能库**（`plugins/skills/`）：skill = 本机实测验证过的操作经验（SKILL.md），
日期层级存放，同样进 scout 索引。本仓不预置技能——技能是环境相关的，
请在你自己的机器上实测后积累。

## 多实例部署

"多 agent"= 多个独立端口的进程。推荐至少跑两个实例互为备份：

- **实例之间平等（自举）**：源码保持一致——改动先落一处，再同步到另一处；
  **配置与提示词各自独立**，每个实例可以有自己的身份提示词和部署参数，互不覆盖。
- **升级二进制时留一个旧版活着**：别两棵树同时换新。旧二进制实例就是救生艇，
  新二进制出问题时它还能起来救场。
- **换二进制由人指示，agent 不主动换**：改完源码不擅自往任何运行树落二进制，
  等人说"换"再换。

## 许可

MIT（见 [LICENSE](LICENSE)）。
