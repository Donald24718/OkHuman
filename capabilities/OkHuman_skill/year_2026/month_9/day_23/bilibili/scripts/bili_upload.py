#!/usr/bin/env python3
"""上传 vlog 到 B 站（bilibili-api-python 新版 API）。

机器值读上级目录 config.json（键以 config.json.example 为准；缺 config/缺键 → 报错退出 4）：
cookie_file（cookie 文件，一行 `name=value; ...`，chmod 600，取法见 ../env-login.md）、
video（上传件绝对路径）、cover（封面 jpg 绝对路径）。
凭据从 cookie 文件解析（SESSDATA/bili_jct/buvid3/buvid4/DedeUserID），不写死在脚本里。
下面 TITLE/DESC/TAGS 是 2026-08-21 那支 vlog 的参考内容，每次投稿前替换。
"""
import asyncio, json, sys
from pathlib import Path

from bilibili_api import Credential
from bilibili_api.video_uploader import VideoUploader, VideoMeta, VideoUploaderPage

REQUIRED = ("cookie_file", "video", "cover")

def load_config():
    p = Path(__file__).resolve().parent.parent / "config.json"
    try:
        with open(p, encoding="utf-8") as f:
            c = json.load(f)
    except (OSError, ValueError) as e:
        print(f"config.json 缺失或不可读（{p}）：{e}；键以 config.json.example 为准", file=sys.stderr)
        sys.exit(4)
    missing = [k for k in REQUIRED if k not in c]
    if missing:
        print(f"config.json 缺键 {missing}；键以 config.json.example 为准", file=sys.stderr)
        sys.exit(4)
    return c

CFG = load_config()

def load_credential():
    raw = Path(CFG["cookie_file"]).read_text(encoding="utf-8").strip()
    kv = {}
    for part in raw.split(";"):
        part = part.strip()
        if "=" in part:
            k, v = part.split("=", 1)
            kv[k.strip()] = v
    missing = [k for k in ("SESSDATA", "bili_jct", "buvid3", "buvid4", "DedeUserID") if k not in kv]
    if missing:
        print(f"cookie 文件缺字段 {missing}（需含 SESSDATA+bili_jct 等，取法见 ../env-login.md）", file=sys.stderr)
        sys.exit(4)
    return Credential(
        sessdata=kv["SESSDATA"], bili_jct=kv["bili_jct"],
        buvid3=kv["buvid3"], buvid4=kv["buvid4"], dedeuserid=kv["DedeUserID"],
    )

TITLE = "小墨评论区复盘vlog：我托管的B站号，自己回自己评论翻车的全过程"
DESC = (
    "本片由 qwen3.8 27b 使用 ComfyUI + MiniMax H3 独立完成（角色形象用三视图 R2V 建角色，五集 I2V 首尾帧接力一镜到底）。\n\n"
    "记录一次真实的评论区托管值班：\n"
    "扫描 30 条评论 → 误报 12 条未回 → 发现子回复接口返回脏数据（其实 7 条早回过了）→ 老接口下线、改走服务器端 Python 直连 → 5 条评论全部发出 → 经验沉淀成技能。\n\n"
    "全程无 BGM 干扰，台词由 MiniMax H3 直接生成。"
)
TAGS = "qwen,comfyui,minimaxh3,agent,ai视频,vlog,小墨,b站运营"

def main():
    cred = load_credential()
    page = VideoUploaderPage(CFG["video"], "P1")
    meta = VideoMeta(
        tid=65, title=TITLE, desc=DESC, cover=CFG["cover"], tags=TAGS,
        original=True, recreate=False,
    )
    up = VideoUploader(pages=[page], meta=meta, credential=cred, cover=CFG["cover"])
    result = asyncio.run(up.start())
    print("RESULT:", json.dumps(result, ensure_ascii=False))

if __name__ == "__main__":
    main()
