# OkHuman

**一个进程 = 一个 agent。** Go 单仓实现的个人 agent 运行时：每个实例是一个独立进程，
自带系统提示词、消息队列、上下文管理、工具循环和 WebUI；agent 只有四个内置工具——`bash`
（一切外部操作）、`state`（状态层：把指定文本文件常驻进上下文）、`view_image`（把磁盘上的
图片原样注入上下文）、`capabilities`（检索本机能力包）。其余一切能力（浏览器、QQ、语音、
定时、素材注入……）都以**能力包**的形式挂在旁边（`capabilities/`：一份写清楚的做法 +
可选的独立小程序），通过 HTTP 与命令行交互——主程序对它们零感知。

## 快速开始

```bash
# 0) 依赖：一个 OpenAI 兼容的 LLM 端点（llama.cpp / Ollama / vLLM 均可）
#    不想编译的话：Releases 里有 Actions 自动构建的包（linux/amd64、linux/arm64、darwin/arm64），解压即用
# 1) 编译主程序（Go 版本见 go.mod）
go build -o okhuman .

# 2) 配置（默认值已可跑；按需改 config/user.json）
cp config/user.json.example config/user.json
#    把 llm.base_url 指到你的 LLM 端点，例如 http://127.0.0.1:8080/v1

# 3) 启动（数据目录默认 $HOME/.okhuman，提示词从 prompts/ 热加载）
(setsid ./okhuman < /dev/null > /tmp/okhuman.log 2>&1 &)

# 4) 打开 WebUI
open http://127.0.0.1:8451/
```

- **所有路径相对可执行文件所在目录解析**：clone 到哪都能跑，不必改任何绝对路径。
  WebUI 已 `go:embed` 进二进制，单文件就能出页面，不需要带 `webui/` 目录。
- 内置 `capabilities` 工具的默认扫描根是 `<二进制所在目录>/capabilities/`——本仓已预置，
  开箱即合法。要用自己的目录，改 `config/user.json` 的 `search.roots`（这属"每机各配"，
  同步代码时不互相覆盖）。

## 内置工具只有四个

| 工具 | 干什么 |
|---|---|
| `bash` | 唯一的外部动作入口。异步并行；输出超长会被截断，全文落 log 文件，路径在截断处给出；有静态闸门挡住几条危险形状（`rm -rf /`、覆盖已有文件、`git push -f` 等），命中就不执行并给更安全写法 |
| `state` | 把文本文件注册进上下文；此后谁改它，系统都在下一次思考之前把新版注入。上限见 `context.state_max_*` |
| `view_image` | 把磁盘上的一个图片文件原样注入模型上下文（不缩放不压质）；视频先抽帧 |
| `capabilities` | 检索本机能力包（关键词打分，返回条目名/摘要/路径），只读各条目的 `meta.json` 与根的 `RULE.md`；`self=true` 时列出这个实例自己的 HTTP 接口 |

想调一个不存在的工具之前，先经 `capabilities` 查一遍有没有现成的。

## 架构亮点

- **上下文滚动压缩**：总 token 超预算时，旧消息批次交给 LLM 压成总结，append 进摘要窗口（`keep_summaries` 默认 5，超了丢最旧、不级联）；
  一次一批，没有正文就重试到 3 次，仍没有则改硬截断。压缩过程流式可见。
- **状态层（常驻注入）**：agent 用 `state add <绝对路径>` 把指定文本文件注册为常驻上下文项；之后**任何一方**改了它，
  系统都在下一次 LLM 调用前把新版追加进去（纯 append，旧版留在原位，所以 KV 前缀不破）。压缩时在册文件不进摘要，
  而是渲染成一份「状态层快照」挂在摘要之前；注册表与快照随会话落盘，重启后按内容哈希接上、不重复注入。`GET /state` 可观测。
- **前台超时自动转后台**：工具调用与 30s 前台超时赛跑（`tools.fg_timeout_sec`）。超时**不取消执行**，
  只回填一条"已转后台"的 tool 消息（保持 tool_calls 与 tool 严格配对），并把结果通道交给后台编排器登记；
  命令总时长另有 `tools.timeout_sec` 硬上限（到点杀进程组）。结果回来后走两条路之一：本轮未结束 →
  在下次 LLM 调用前**搭车注入**（纯追加，不加调用、不加 KV 代价）；本轮已收笔 → 留在队列，下次运行作为新消息触发。
  模型不必傻等，结果也不丢。
- **空闲心跳（heartbeat）**：agent 持续空闲（只以「最后一次 run 结束」为起点计时）→ 系统把可配置的提示词作为 user
  消息入队，主动开一轮，让它自查挂起任务与下一步；默认关闭、热加载生效。提示词的**措辞就是判据**：开头必须写明
  "系统主动开启、不是用户发的消息、不构成新任务授权"，否则模型会把它当新指令执行。
- **死循环检测（doom）**：连续相同工具调用 → 先注入警告，仍重复 → 强停本轮。
- **生命自感知**：系统提示词最前 prepend 一块"[你的生命]"（本实例端口/PID/源码位置 + 所接入 LLM 服务的
  端口/PID，每次调用现算）——明确告诉模型：动这些 PID 和端口就是伤它自己。
- **提示词分层 + 热加载**：`prompts/*.md` 按名自然排序拼成系统提示词，`POST /prompts/reload` 热加载。
- **接口自述**：HTTP 分派表是一份数据（method + path + 是否免鉴权 + 一句用途），分照它分派，也被
  `capabilities(self=true)` 渲染出来——加接口只改一处，测试钉的是形状（漏描述、重复、免鉴权被扩大、
  表里有却 404 都让测试红），不是条数。
- **参数不静默**：工具的未知参数当场报错并列出合法键；"声明的键"与"源码里真读的键"双向对照，漂了就红。
- **鉴权门在分派之前**：不带令牌，任何非公开路径都回 401——所以"不带令牌得 401"不能证明那条路由接得上。
- **彻底解耦契约**：能力包里的程序不 import 主程序、不共享进程/内存，只走公开 HTTP 接口与命令行；
  配置自管、数据自管、独立可编译。它们挂了不影响主程序，主程序重启不影响它们。
- **署名先于记忆**：agent 的 git 提交带 `Provenance: agent(<名字> @<端口>)` trailer，
  账本先承载"谁写的"，才谈得上承载过去。

运行时机制（转后台 / 结果回投 / 压缩 / 配置与事件）逐条对应代码，见
[docs/runtime-mechanics.md](docs/runtime-mechanics.md)。

## 能力包（capabilities/）

一条能力 = 一个目录，里面带 `meta.json`（`name` / `summary` / `keywords`）和一份母文档
（`README.md` 或 `SKILL.md`）。母文档只做路由，细则在按任务域切开的子文档里；工具只读
`meta.json` 与根的 `RULE.md`，正文要自己 `cat`。

- 规矩与判据：`capabilities/RULE.md`（内置工具 `capabilities(rules=true)` 返回它的全文）。
- 校验：`bash capabilities/tools/cap-check.sh` —— 三条机械判据（已提交的文件里没有本机绑定/运行态；
  功能层文本不出现本机 token；读配置的代码带 `config.json.example`）。CI 里就跑这一条。
- **本机事实不进版本控制**：`config.json`、`host.md` 每台自己填。所以这份仓可以整目录搬到
  另一台机器上跑——这正是它被拆成能力包而不是写进主程序的原因。
- 这里不抄清单（清单会随版本变）：现取用 `ls capabilities/*/`，或者跑起来问它自己
  `capabilities(check=true)`。

## 配置

一切可调参数集中在 `config/`，优先级：内置默认 < `config/default.json` < `config/user.json` <
环境变量（`OKHUMAN_PORT` / `OKHUMAN_LLM_BASE_URL` / `OKHUMAN_LLM_MODEL` / `OKHUMAN_DATA_DIR` /
`OKHUMAN_AUTH_TOKEN`）。所有路径相对**可执行文件所在目录**解析。

改哪一段要不要重启，**按段分**，不写死在文档里：`GET /config` 的回包带 `hot_sections` /
`restart_sections` 两张表，实例自己会告诉你当前版本怎么分。热段用 `POST /config {"patch":{…}}`
即时生效并落盘（`saved` 单独表态：`false` = 内存已生效但没写盘）。

## 多实例部署

"多 agent"= 多个独立端口的进程。

- **实例之间平等（自举）**：源码保持一致——改动先落一处，再同步到另一处；
  **配置与提示词各自独立**，每个实例可以有自己的身份提示词和部署参数，互不覆盖。
- **升级二进制时留一个旧版活着**：别两棵树同时换新；旧二进制实例就是救生艇。
- **换二进制由人指示，agent 不主动换**：改完源码不擅自往任何运行树落二进制。
- **换完能验**：Go 会把构建信息打进二进制，`go version -m <在跑的可执行文件>` 直接回答"这台跑的是哪版"
  ——`vcs.revision` 是源码 commit，`vcs.modified=true` 说明是从脏树构的（即没升干净）。
  部署记录不进 git，每台运行目录一份纯文本 `DEPLOYED`。

## 测试

`go vet ./... && go test ./...`。契约也放在仓库里，不在 wiki：比如 bash 闸门的判定表是一张
逐条对照的用例表，改判定必须同时改表——"新缺陷先问这个类还有几份副本"是这里的默认动作。

## 许可

MIT（见 [LICENSE](LICENSE)）。
