# qq-channel — 媒体进出（outbox 2026-09-24 立 / attach 2026-11-11 / 入站按实例分 2026-11-12）

## 出站：发文件一律显式投递，用子命令、不自己拼路径

```bash
./okhuman-qq-bridge attach <文件>   # 按 OKHUMAN_SELF_URL 认出我 = 哪个实例 → 取 config 里属于我的那个 bot
# 可选 --bot <app_id> / --to <实例id>；--dry-run 只打印将投给谁，不落文件
```

- 映射写在 config（`instances[].url` + `bots[].instance`），不用手抄 app_id；认不出自己 / 该实例配多个 bot / `--bot` 与实例不符 → **报错不猜**（猜错就发进别人的会话，收不回）。
- 手写法 `cp … "outbox/<botAppID>/"` 仍可用，但可能被 2s 轮询拾到半截文件（attach 先写 `.staging` 再 rename）。**`attach` 回「已投递」只代表进了 outbox，不代表已发出**——确认要看到日志行「文件已发：<name>（type=…）」（该日志在哪：按 `run.md`「启动 / 停止 / 重建」的日志落点方法找）；outbox 实路径 `data/channels/qq/outbox/<botAppID>/`，里面只剩空 `.staging` = 没有卡着的待发文件（2026-11-24 两台机器都靠这条确认真发出去了）。
- **发出去就删掉原文件**（2026-11-12 改：原先归档 `sent/`，到那天已积 475 个 / 730MB 且无 retention；要留档在 attach 前自己存一份）。失败留原位重试；图片扩展名按图片、其余按文件。**上限 4.5 MB**（源码 `maxFileSendBytes`，QQ 官方约 6MB 留余量预检）：超了每 2s 报「文件超 4.5MB 上限未发」并一直留原位（2026-11-18 实测 5.0MB 的 mp3 卡了 11 分钟；`ffmpeg -c:a libmp3lame -b:a 192k` 压到 3.1MB 即发成功）。**动画走 mp4**（`.mp4` 自动 type=2，同一 4.5MB 限）：2026-11-26 实测 1280×720 高活动量 GIF 相邻帧 33% 像素在变 → 64 色下 ~244KB/帧，40 帧/4s = 10.3MB 必超（960×540 也 7.1MB），同内容 h264 crf23 只要 2.4MB。要压 GIF：PIL 的 `colors=` 对 L 图无效且不做帧间复用，用 ffmpeg `palettegen=max_colors=N` + `-filter_complex "[0:v][1:v] paletteuse=dither=none"`（paletteuse 没有 max_colors，色数由 palettegen 定）。

## 入站

主人发来的附件先落 `/tmp/qq-inbox/<实例 id>/<ts36>-<安全名>`，再把 `[QQ附件] <绝对路径>` 随用户文字一起经 `/enqueue` 入队；纯图片也触发一次回合，部分附件下载失败则只带成功的，全部失败则不投递。图片仍需 agent 用 `view_image` 读取，路径不会自动注成图片。按实例一口，默认留 1 天、在下次落盘时清（tmpfs 占内存）；**要长期用的素材当场拷进工程目录**。**入站在常驻进程里跑，改这条要重启桥。**

## 失败与限制（历史坑，已修）

- QQ `/v2/users/{openid}/files` 返回的 `file_info` 是 **base64 字符串**不是对象，按 map 解析恒 nil → 报"缺 file_info"（09-24 修）。
- 文件消息 `msg_seq` 原用 WS 会话 seq（`c.seq`），与文本消息的 `c2cMsgSeq` 不同源，回退被 QQ 拒 → 统一 `nextC2CSeq()`。
- 正文里 `[File: <路径>]` 自动发文件曾存在，因纯副作用（思考段引用路径就误发）整块删除（2026-09-24）。别再指望"提到路径就自动发出去"。
