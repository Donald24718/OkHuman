# computer — 往应用里输入文本

## 做法

- **先要输入焦点再谈输入**：`windowactivate <ID>`（有 100–250ms 延迟，见 `click.md`）→ 按当次截图现算坐标点一下输入框 → 才 `type` 或粘贴。**没有 X 输入焦点时两条路都不进框**（2026-12-06 小红书网页的 contenteditable：喂两次剪贴板 + `ctrl+v` 毫无反应，`windowactivate` 后 `$XU type "测试abc"` 立刻进框，中文也可用、不必绕剪贴板）。
- **长文本走剪贴板**：`(setsid xclip -selection clipboard -i 文件 &)` 然后 `key ctrl+v`。**每次粘贴前重新装填**（xclip 服务过一次可能已退出，前台 xclip 一退内容就没了）。
- 起 xclip（以及一切不退出才干活的进程）必须脱离三件套：`printf … | setsid xclip -selection clipboard -d :0 >/dev/null 2>&1 &`——**管道喂输入时不要加 `< /dev/null`**（它会把管道顶掉、粘贴内容为空）。缺重定向时 xclip 持有 selection 不退出、还占着输出管道写端 → 命令被挂住直到下一个 xclip 顶替它，实测挂等 167–225 秒（对照实验见 `LESSONS.md` 2026-10-31）。
- 纯中文可走 `$XU key U+码点`（逐码点，免剪贴板）。

## 已知不靠谱的输入方式（实测）

- **`type`/`key` 会丢字符**：`type` 吞连字符（`creator-micro` → `creatormicro`）、混排 ASCII 被中文输入法当拼音吃、标点丢 → 带符号的串一律走粘贴；`xdotool key` 拒 `.` 和 `-`（被当 key-sequence 分隔符，含 `llama.cpp`、`-np` 会丢）→ 用 keysym 名 `period` `minus` `slash` `parenleft/parenright` `braceleft/braceright` `comma`。
- **type 的焦点路由非原子**：同一字符串的字符可散落到不同窗口或丢失（实测 16 字符 → 1 进 xed、7 进 terminal、8 丢失），还会顺序错位（开头三个字跑到末尾）。**重要输入后必须截图逐字核对再提交。**（2026-12-14 微信聊天草稿框：粘贴成功后框内只显示末尾两三行，核全文要在输入框上 `scroll --dy -3` 上翻再截图，别照半屏判定粘贴被截断。）
- **微信 Linux 4.x 的输入框里 `type` 完全失效**（中文 ASCII 都进不去，stderr 报 `Serial number of failed request`），但直接喂 `key a` / `key U4F60` 正常 → **首选剪贴板 + `ctrl+v`**（2026-12-07 朋友圈评论框：100 字带「——」「：」一次进框、标点无损），或逐 keysym 喂（配方见 `LESSONS.md` 2026-10-01）。
- 单实例应用不是 type 的干净靶（`open xed` 不带参数会把文档挂进用户已有窗口的标签）→ 测输入要带文件参数或选多实例应用。
- 应用快捷键可能被用户重映射（例：一台的 xed 切标签是 Alt+1..9；本机重映射现状见 host.md）→ 键盘操作前先查 `~/.config/<app>/accels`。
- `tesseract`（chi_sim）对微信这类小字输出乱码（一台实测；本机 tesseract 状态见 host.md），**OCR 标定这条路要逐机验证后再用**。
