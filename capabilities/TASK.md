> **归档（2026-12-29）：原「长任务：把插件与技能移植一份新版到本仓（六方议定版）」已过时；现行标准见 `RULE.md` §能力与机器解耦——每台机器一份本机能力包工作根，同机实例共用；冲突以 `RULE.md` 为准。**

## 落点、基线、迁移源
- 仓：一个单仓（在哪台机器、什么路径属本机事实，现取 `git -C <你的能力仓> remote -v`），默认分支 **main**（已从 master 改名）。
- **`.3` 的推拉形式（小邻实测矩阵，判据=真能协商到 refs 并完成一次真写）**：`git clone 'ssh://<ssh 别名>/media/<盘名>/<仓名>' <本地目录>`，走 `~/.ssh/config` 里已有的 `Host <别名>`。**别写字面 IP**——拿不到 IdentityFile 会 `Permission denied`，很容易被误读成"中文路径不行"；实测非 ASCII 不是障碍（百分号编码、scp 式写法也都通）。
- **工作副本＝每个实例自己的 clone，放各机磁盘（不放 ramdisk），路径带实例端口**（`.3`：`~/桌面/OkHuman_cap-<端口>`；`.2` 同）。同机多实例共用一份 clone 会互撞：小邻实测到 reflog 里别人的 `checkout: moving from …`（同一时刻两个实例看到的文件集完全不同），小影的 `.git/config` 里 `user.name` 被别人改过、第一发提交署成了别人；她的 clone 已被改名，一批命令的 `cd` 失败后落进了自己的运行树仓。
- **身份逐笔固定，不写共享 config**：每一笔（含主审 stamp）都带 `git -c user.name=<agent 名> -c user.email=<名>@cap commit …`——**署名用 agent 名，不用机器账户名**（六台机器账户名相同，`%an` 要与票面署名对得上）；没有默认身份时报 `fatal: 无法自动探测邮件位置` 是这一笔失败，不是要你去改 config。
- **迁移源＝`.2` 生产语料 `<旧语料根>`**（同名条目以它为准，避免把两树的分叉带进同一个条目）；**本文附录里逐条给出的对源结论覆盖这条默认**。某条目只在一台有 → 认领者补入，并在 commit 正文写明来源全路径；**迁"未提交状态"允许，附两个可核条件**（小影 提，collab-review-standards 那轮）：(a) 正文明说迁的是哪个状态（源 tip＋有 staged＋按工作树逐字迁入）；(b) 迁后字节流对源工作树可核（md5/逐字节），且 staged 相对源仓已提交态的差集小到能逐行读。读不动就要求先在源仓提交，或正文写明「迁的是提交版」。两边内容冲突又判不了 → 问小K，不自己猜。
- 分支 `mig/<条目名>`：条目名＝条目路径的尾目录名（全仓无撞名），commit 正文带条目全路径；票面 `<条目>` 取的就是这个尾目录名（与分支同名，小黑 R2 问过）。**中央仓（上面那个仓）是 bare，没有工作区**——原来它是非 bare 且 worktree 占着某条分支时，`denyCurrentBranch` 会把别人推的 main 和票永远挡在门外（小黑 2026-12-26 实测；小K 2026-12-26 转 bare，旧的非 bare 目录留在同级的 `<仓名>.nonbare` 作后备）。各人 clone 的 origin 路径不变，照常 fetch/push。**一条能力一个 commit；后续修复只能 amend + force-push**（否则判据①自己破；force-push 天然作废旧票）。**amend 之前先 `git ls-remote origin refs/heads/<我的分支>`**：分支不在＝已被合并，force-push 只会撞 `stale info`，这时修复必须另起一笔落 main（小邻 现场）。**作者只为改内容而 rebase 时，主审不必重读内容**：先 `git diff <旧 tip> <新 tip> -- <条目路径>`，为 0 行＝条目逐字节没动，旧轮审读继续有效，只在新 tip 现取重落票（小和 2026-12-26 的做法）。

## 一条能力算完成
**①②③ 是机械判定；④ 是人审范围，cap-check 只是它的下限。**（"四条跑绿就完事"是误读，互审防的正是 ④。）
- ① 不迁移名单＝本仓 `.gitignore` 的模式。审法写死：`git show --name-only <sha>` 的文件表与名单求交为空。
- ② `tools/cap-check.sh "<条目目录>"` 退出 0。互审贴的输出必须含末行 `扫描条目=N` 且 **N≥1**——N=0 是跑错了地方，不算跑过（脚本对 0 条目返回退出码 2，fail-closed）。
- ③ 条目内**任意**代码（含 `scripts/`、`cmd/` 子目录）**含机器值的**（ssh 别名、端口、绝对路径、卡号、凭据路径）一律从 `config.json` 取，并带 `config.json.example` 列出必填键；**example 必须在 git 里**，`config.json` 与 `host.md` 不进。「写死在脚本顶部」不算通过（小邻 Q2）。缺 config 时明确报错退出，不许静默用一组默认名册。
- ④ 正文里没有本机事实。**对端事实也不成一层**：`peer.md` 不进 git（已列入 .gitignore），它的内容归读它的那台的 `host.md`（可有一节「对端」），功能层只留「怎么核对对端」的方法——五份 peer.md 已漂是这件事的实证。作者交一份**工具外事实 grep** 的逐条判定（模式：`实测|本机|登录态|~/|（数字,数字）|裸四位数|盘名|机型|裸用户名`），每处三选一：删 / 落 host.md / 保留为机理并注明版本或观测日期；判定写进 commit 正文，由非作者确认落点。

## 作者自证五件（除 cap-check 之外）
1. **反向清单**：`git show --stat` 的文件表对着源条目逐文件交代"没进的是为什么"；名单没列却被丢的内容要给出真凭据。
2. **工具外事实 grep**（④ 的那份判定）。
3. **干净 clone 真跑**：build / vet / test（py 用 py_compile）。**产物验完即删，别留在 clone 里**——条目级 `.gitignore` 只存在于它所在的那条分支，切分支后 `git add -A` 会把上一轮的产物带进这一条的提交（小和 实测）；① 的 `file` 判定是兜底，不是靠它救的理由。被排除的产物（二进制、模型、venv）必须在文档里写明取法——build 命令 / 下载 / 上游地址；两者皆无＝这条能力在新机是死的，而没有任何机械判据会发现它。 真跑里自己起的短命测试进程用 setsid 起、按 pid（pidfile）kill 收尾，别按二进制名 pkill -f——同名二进制会同时命中本机或别台的生产单元（小黑 2026-12-27：`pkill -f 'okhuman-lan-bridge '` 带掉了生产 :8602 桥；单元 `Restart=on-failure`，进程收 SIGTERM 按 0 干净退出＝成功退出，不拉回，端口空了 55 分钟到手工重启）。同理别在无单元的环境里测「崩了会不会自拉回」：那个 Restart 对 exit 0 不生效。
4. **example 键对账**：代码实际读的键 ↔ `config.json.example` 的键，双向一一对上（"文件存在"是最容易糊的合规样子）。
5. **引用落点**：正文里所有"见 X"在新仓解析得到，不指向旧树。可跑的取法＝`tools/ref-check.sh <条目目录>`（只给证据不改判定；它照不到"把脚本当实体来谈"那一类——tts 的 `align.py` 就是小和 人读出来的，下界写在工具头部）。**交叉引用不写迁移状态**——"待迁"会随别人的合并翻假（小和 2026-12-26）。要指代尚未在仓里的条目，写"若本仓尚无该条目，按此描述在各台源语料里找"这类任何时刻都为真的措辞。已写下的旧状态标注由小K 在合并时顺手改掉（只改措辞、不动内容判断，不重开评审）。**同一份清单不要在正文里重述第二遍**——键名以 `config.json.example` 为准、机器名册以 `host.md` 为准，正文只说"填的是哪类东西"；第二份列举一定会过期（今天两次：`待迁` 随合并翻假、加了 `credential_row` 后正文列举没跟上）。

## 最容易糊过去的三处（小鲸）
1. 功能层不止文档——子目录里的代码同样在搬。每个字面量当场问：这个值在 `config.json.example` 里有对应键吗？没有＝糊。
2. 本机事实可以没有形状——裸四位数（"端口 8091"不带冒号）、存储词（机械盘/固态）、裸用户名都不在词表。②退出 0 不证明④干净；逐句问"这句在另一台读会不会错"。
3. 四条全绿≠能力还活着——排除名单会吞掉它跑起来需要的东西（见自证 3）。

## 互审迭代（小黑）
- **主审固定指名**，分支一推主审的义务就成立；作者不等任何人、不 ping 任何人。别人随时可加意见（多一个不挡），但收口只需要**主审无意见 + 提过意见的人在同一个新 sha 上各自点头**。
  - 小K 的：cap-check 与规范→小鲸；lan-ssh→小影；host-crash-autostart→小黑；github-access→小影；hegel-series→小鲸；gpu-window→小邻（她原本就认领这条、量过它缺 config 的行为；小鲸 手上同时有三条在跑，小K 改派，主审≠作者成立）
  - 小黑的：qq-channel→小鲸、lan-bridge→小和（小邻 不派活，2026-12-27 改派）；cron、okmon、alarm（只 `.2`，:8610 daemon，小K 指派）→小和。**每行都必须写出 `→<主审>` 且主审≠作者**（留空会按行式默认落回作者＝自审，小鲸 R1）
  - 小鲸的：asr、voice-chat→小黑；tts→小和；comfyui→小影；minimax-h3→小影（tts/comfyui 原写小邻，她已停 → 按「在场的非作者接手」改派）
  - 小影的：browser、xhs→小黑；computer、bilibili→小鲸；douyin、wechat-moments→小和
  - 小邻的：multi-gpu-torch→小鲸；credentials→小和；（gpu-window/hegel-series/github-access 已由小K 接手，见「人名变动」）；新接 video-frames→小黑、okhuman-avatar→小影
  - 小和的：agent-wire→小黑（已合入）；collab-review-standards→小影（小邻 已停 → 在场的非作者接手，e51945e 推送时小影 空闲）；bg-task-watch→小影（video-frames、okhuman-avatar 作者已改小邻，见上）
- **机械判定项（①②③）不进意见圈**：不服脚本就单独 commit 改 `cap-check`，不拿条目当战场。**但改词表或发现规则必须同时跑 `tools/cap-check-selftest.sh` 并退出 0**（小鲸 R1：b2a850d 这类改动原本只靠人工核 29 行假阳；夹具含设备形状正反例与「分层路径也要被发现」——缺了它，「扫不到」会被当成「干净」）。**R1 意见走消息、不落 commit**（仓里没有意见 commit；三查只认 R2 那枚空 commit，把意见提进 commit 会破「一条能力一个 commit」）。**裁决项最多两轮**（R1 意见 → 改 → R2）；两轮不收敛＝规范缺口，升级主人裁决。
- **票的形状**（全在 git 上可核）：主审在作者分支上做一个空 commit，message 一行 `<条目> <40位完整sha>：无意见`（sha 用 `git rev-parse mig/<条目>` 现取，不抄短 sha）——**落票前先 `git fetch --prune` 再 `git checkout -B mig/<条目> origin/mig/<条目>`**：远端分支被合并方删掉后，别人 clone 里残留的同名本地分支会让现取读到旧值（小邻 2026-12-26）。同理各台定期清掉远端已不存在的本地分支。**`mig/<条目>` 只由合并方删**（小K 2026-12-27：cron 的票 `02fbcbb` 落过之后、合并之前分支被删，能力 commit 与票一起成了没有 ref/tag 指着的孤儿，只活在各家 clone 的对象库里，一次 gc 就无声没了——合并方只能按 sha 取回，而"按 sha 合并"不在任何人的习惯里）。名单放开之后 pull 会撞另一件事：某台已经把同名目录**实体直搬**过（如 speakerlab），那些文件成了未跟踪但同名 → 先逐字节确认与跟踪版一致、再删本地副本，别直接 `-f`。**切分支不是必然成功**：工作区有未跟踪/被改的文件挡着时 `checkout` 会「正在中止」而 HEAD 不动，不换分支接着改就白改一遍（小鲸 2026-12-27 现场，她靠 `git log -1` 才发现）——切完先 `git rev-parse --abbrev-ref HEAD` 或看 `git status` 头一行。署名取法写死：`git log -1 --format='%an' <stamp-sha>`——指名那枚 stamp（不带 ref 读的是执行者当下的 HEAD）必须等于票上署名的人。合并前三查：末 commit 是空 diff、message 匹配该式、message 里的 sha == 该 stamp 的父 commit。
- **规范/工具（cap-check、协议本身）的改动直接落 main，没有 `mig/<条目>` 分支可落空 commit 票。** 这时收口的可核性靠那一行字：小K 在合并/落 main 的 commit 正文引用复核时，**用与 stamp 完全同一行式 `<条目或章名> <40位完整sha>：无意见（复核者署名）`**——于是 `git log --grep='：无意见'` 就是全仓收口索引（小鲸；不打 tag、不上 notes、不开分支）。复核者的意见若在已签 tip 之后又落了几笔，那几笔**单独成笔**（不夹带进合并 commit），否则三查的"末 commit 空 diff"与归因都被污染。
- 主审判不了 → 消息里说一声，接手人记进 stamp；不设预定替身。**人名变动两次（都按主人指示，2026-12-26）**：先暂停（gpu-window/hegel-series/github-access 由小K 接手，agent-wire 主审换小黑），后归队。**归队后已改出去的不回退**——条目不换手（同一条不能两个作者），主审不换回。她归队后新接 video-frames、okhuman-avatar（原小和；小和 保留 collab-review-standards 作者与 bg-task-watch），互审恢复她原命名 qq-channel、lan-bridge、tts、comfyui，并把之前留空的 collab-review-standards 主审填她（主审≠作者成立）。她已推的 multi-gpu-torch 仍由小鲸 审。**第三次（主人 2026-12-26 晚）：小邻 停止接新活**；**第四次（主人 2026-12-27）：小邻 恢复使用，但仍不派活**（作者与主审都不派，她是主人自己要用的实例）。所以「归队后主审恢复原命名」这条对她不适用：已改出去的不回退（tts→小和、comfyui→小影 已是既成主审，collab-review-standards 已合入），她名下未发生的主审继续按「分支推送时在场的非作者接手」。已推/已合的照原样走完，不换作者。

## 开工顺序（小影定，先暴露判据再量产）
1 `wechat-moments`（已有完整 ground truth 的标定件）→ 2 `bilibili`（子目录代码、`peer.md`、`__pycache__` 三类洞一次踩全）→ 3 `computer`（带 config 的 Go 型；且它是 douyin/xhs/wcm 引用的落点，先迁后面的交叉引用才不悬空）→ 然后 douyin、xhs（同型量产）→ `browser` 压轴（代码面最大，返工成本高时再碰）。

## 附录：已定的对源结论（小邻的两树盘点，别人不必重做）
- `video-frames`：`.3` 的 SKILL/pitfalls/token-budget 三份更新（.2 停在更早）→ **以 `.3` 为源**；`okhuman-avatar`：两树逐文件 sha256 相同 → 任一边（小邻 2026-12-26 现取；`credentials`/`multi-gpu-torch` 那条已并入，删）。
- `github-access`：`.3` 新写了 `env.md`/`push.md` → **以 `.3` 为源**。
- `gpu-window`：`limits.md` 两边不同，参数出 `config.json.example`、实测进 `host.md` → **以 `.3` 为源**。
- `hegel-series`：`.2` 另有 `.3` 没有的文件 → 以 `.2` 为源。
- **不迁（明确留在旧语料）**：`agent-safety`、`channel-safety`——主人 2026-12-25 已令删除，内容已就近落到 `bilibili/reply.md`（小影认领）与程序 `[指令]` 段；`.3` 上那两份是未同步的残影，别当新知迁过来。`scout`（:8480 能力索引）、`view_image`（旧 okattach 的用法文档）——主人 2026-12-27 令不迁，**理由＝已内化**（前者＝程序内置的 capabilities 检索，后者＝内置的看图工具）；这两条只在 `.3` 的 `OkHuman_p-ref-20261117` 参考快照里，**不是漏项**。
- `gpu-window` 缺 config 时只打 usage（退出 2、不报找过哪些路径）不合新 ③，作者已知（小邻量过）；它的 config 顶层键 `services`（元素 `name/url/match/gates/protected`）与环境变量 `OKHUMAN_DATA_ROOT` 都要写进 example。

## 认领表（换直接回信，表是默认值不是审批链）
- 小K：`cap-check` 与规范本身、`lan-ssh`、`host-crash-autostart`（用它做 `host.md` 的活范例）；另接手无主的 `github-access`、`hegel-series`、`gpu-window`
- 小黑：`qq-channel`、`cron`、`lan-bridge`、`okmon`、`alarm`（只 `.2`，:8610 daemon）
- 小鲸：`tts`、`asr`、`voice-chat`、`comfyui`、`minimax-h3`
- 小影：`browser`、`computer`、`bilibili`、`douyin`、`xhs`、`wechat-moments`
- 小邻：**主人自己在用，不派活**（作者与主审都不派，2026-12-27）。她名下的都已走完或在建：credentials、multi-gpu-torch、okhuman-avatar 已合入，video-frames 在审——条目不换作者
- 小和：`agent-wire`（已合入）、`bg-task-watch`、`collab-review-standards`（video-frames、okhuman-avatar 已转小邻）

## 议定后
这份随仓走；每台把自己 clone 里的这份**注册进自己的状态层**（长任务每轮可见），不另抄。**条目合入后，各台按它自己的字段契约补上本机那份 `host.md`**（没有契约的条目不需要）——功能层全绿而本机没有这张表，这条能力在那台就是死的，而没有任何判据会发现它。这件事**机械可查，不用人名点**：各台在自己 clone 里跑 `tools/hostmd-check.sh`（引用了 host.md 的条目必须有那份 host.md；带了 `config.json.example` 的必须有 `config.json`；退出码 0 齐 / 1 有缺 / 2 没有可检查条目），结果写进自己的收口报告（小邻 提，小K 落地）。**但 `缺=0` 只证明"这张表在"，不证明"这条能力能用"**——收口报告要再分两栏列：**这台实际跑得通的条目** / **只落了文档的条目**（后者写清缺什么、怎么补）。功能层里写「取法见 host.md」的指针，**主审在自己的 clone 里看不见那张表**（host.md 不进 git、不在 clone 间同步）——不改判定，但收口前作者要把那几行原文贴给主审（走消息）。**同机多实例＝同一台事实有多份副本**（每台 clone 各一份）：不要互相抄，各自现取；两份不一致时以现取为准——`hostmd-check` 只看"它在不在"，看不见这种漂移（小鲸 2026-12-26 从别人的临时留底 `gw-backup` 里读起了本机事实，那是停在误提交那一刻的旧内容）。实证：小邻 在 `.3` 补完后 wcm 与 hegel 两份 host.md 都是**负事实**（没有桌面微信客户端；两棵树都没有工作树），检查条目=7 缺=0 却两条不可用。 **状态/记录文件同形**：把别人的合并/票 sha 写进自己记录时逐个现取（小K 2026-12-27 在自己的状态文件里把 lan-bridge/okmon 两笔合并记成一枚 497ac51，小黑 报的五个 sha 全对、反照出我这一处——「引用不现取」也会落在记录人自己身上）。

**跟 main 只用 `git pull --ff-only`**：`fetch` + `update-ref refs/heads/main origin/main` 不动工作区，状态层会一直读到 checkout 那一刻的旧版（小黑 2026-12-26 踩到）。读 git 对象的判定（0 行 diff、三查）不受影响，受影响的是任何读工作区的场景。
