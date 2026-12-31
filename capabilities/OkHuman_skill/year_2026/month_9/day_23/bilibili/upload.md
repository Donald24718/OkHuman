# B站 · 投稿视频（bilibili skill 的子模块）
> 登录态在 `env-login.md`；现成脚本 `scripts/bili_upload.py`（机器值读本目录 `config.json`，键以 `config.json.example` 为准）；§4 已验证死路、§5 WBI 在 `dead-ends.md`，别在子模块重抄。

## 8. 视频上传（bilibili-api-python，2026-08-21 实测成功 BV18D8T6jE5r）

浏览器上传页是重型 SPA，headless 渲染进程会被回收（page context closed），**别走浏览器**，直接服务器端：

```bash
# 库装在独立 venv（清华镜像快）
uv venv /tmp/biliup && uv pip install --python /tmp/biliup/bin/python \
  --index-url https://pypi.tuna.tsinghua.edu.cn/simple bilibili-api-python aiohttp
# 本机没有 uv 时等价写法：
python3 -m venv /tmp/biliup && /tmp/biliup/bin/pip install \
  -i https://pypi.tuna.tsinghua.edu.cn/simple bilibili-api-python aiohttp
```

新版 API 注意（和网上旧教程不同）：
- 从 `bilibili_api.video_uploader` 导入，**不是**顶层 `bilibili_api`：
  `from bilibili_api.video_uploader import VideoUploader, VideoMeta, VideoUploaderPage`
- `Credential(sessdata, bili_jct, buvid3, buvid4, dedeuserid)` —— 从 cookie 文件解析（五个字段，文件路径见 `config.json` 的 `cookie_file`）
- 一个 P 用 `VideoUploaderPage(视频路径, "P1")`
- `VideoMeta(tid=65, title, desc, cover=封面jpg路径, tags="英文逗号分隔", original=True)`
  - **标签上限 12 个、单个 ≤20 字**（2026-10-05 实测：给 20 个直接报 `21005 Tag不能为空，总数量不能超过12个`，整个上传回滚，改完重传）
  - cover 传本地 jpg 路径（可从视频抽帧：`ffmpeg -ss 1.5 -i in.mp4 -frames:v 1 -update 1 -q:v 2 cover.jpg`）
  - `tid=65` 在网页端显示是 **游戏 → 网络游戏**（不是「科技」；11-24 在编辑页实测，本账号历史稿件也都在这个分区）。要真走科技/知识得重新取 tid
  - **AI 声明没有可传字段**（2026-11-23 核过：`VideoMeta` 只有 title/desc/cover/tags/source/dynamic 等；`bilibili_api` 17.4.2 全文无 `declaration`）→ 只能在网页端补。注意：稿件**发布后**编辑页（`member.bilibili.com/platform/upload/video/frame?type=edit&bvid=`）的「创作声明」是灰的、点不开（11-24 实测），标题/分区/标签可改，声明改不了——要补得走投稿流程或手机端
- `VideoUploader(pages=[...], meta=..., credential=cred, cover=COVER)` → `asyncio.run(up.start())` 返回 `{aid, bvid}`
- **慢上行必改超时**（2026-10-26 实测，BV1Qjnd6hEX4）：上行仅 ~0.6MB/s 时（本机带宽实测值见 `host.md`），默认 `request_settings` 超时 30s 会让每个分片超时→`chunks_pending` 无限重传，进程看着"卡住"（CPU 几乎不涨、账号里 0 条在审），9 分钟能重传出 4 倍文件量。开头加：
  ```python
  from bilibili_api import request_settings
  request_settings.set_timeout(900)
  ```
  改完 79MB 两分钟过。别先怀疑文件大小，先测 `cat /sys/class/net/<wan>/statistics/tx_bytes` 的真实上行。
- **别同时起两个上传进程**（同一脚本重复启动会各自传一份，账号侧只会有一条，但白烧带宽）；`pgrep -cf bili_up.py` 会把监视脚本自己算进去，用 `pgrep -cf "work/bili_up.py"`。
- **上传用码率**：B 站自己转码也就 3-6Mbps，上传件压到 ~3.5Mbps（`-crf 23 -maxrate 3.5M`）比 14Mbps 原件快 4 倍且看不出差别；慢网络下先压再传。

- 成功判定：`start()` 返回带 `bvid` 的 dict 即成功；再用 `GET /x/web-interface/view?bvid=...` 查 `state`（0=正常/过审，1=待审）
- **审核中 `get_info()` 的 `tags` 返回空 ≠ 没打上标签** → 用 `video.Video(aid=...).get_tags()` 复查；封面回查 `get_info()["pic"]` 下载核尺寸（2026-10-28）

## 9. 网页投稿页（要带 AI 声明只能走这条；2026-12-18 实测 BV1miUtzwEmc）
- 入口 `member.bilibili.com/platform/upload/video/frame`。视频与封面都在 GTK 文件选择器里选（它记住上次目录）。**按截图读列表行会偏一行**：在整屏图上量出蓝色选中行的 y，再按 24px 行距回推目标行，落点用 `double_click`。
- **封面两个比例各传一次**：「首页推荐 4:3」与「个人空间 16:9」是独立槽，只传一个另一格空着且不报错；传完看右侧手机预览确认。非整幅图先按目标比例补纸（本片用片头标题帧补到 1920×1440 / 1920×1080）。
- 「创作声明」在这里可选＝§8 那条「API 无字段」的唯一补法（本次选「含AI生成内容」成功）。分区是个长列表、没有搜索框——**主人 12-18 定：挂「人工智能」就行，别再翻动画区**。
- 标签框里 `xusectl type` 丢中文（"手绘动画"→"手绘"）→ 走剪贴板粘贴＋回车；系统自动带的标签点 × 删不掉就留着（主人 12-18 指示）。
- 成功判据：页面「稿件投递成功」＋稿件管理列表出现该条；取 BV 直接点开创开看地址栏——`x/space/arc/search` 会被 -799 限流，别绕接口。⚠ 稿件页会**自动播放**（吵到主人），用完 `ctrl+w` 关掉。
