# 发往 OkHuman 实例的请求要带实例令牌（2026-12-25：主程序把 Host/Origin 白名单换成了 Bearer）。
# 令牌按端口现取：<数据目录根>/okhuman-<端口>/auth-token —— 实例启动与每次换令牌都会写它，
# 所以这里不配第二份、换令牌也不用重启语音侧。
# 讲规则不讲配置：实例**生效的**数据目录是 <根>/okhuman-<端口> 就成立（data.dir 会被自动加
# -<端口>），根取 env OKHUMAN_DATA_ROOT（voice_loop / start.sh 从 config.json 的 data_root 导出），
# env 没有时读本目录 config.json 的 data_root；URL 要带显式端口。
# 取不到就返回空头 = 旧实例（不鉴权）的原行为。
import json
import os
from urllib.parse import urlparse

def _root():
    r = os.environ.get("OKHUMAN_DATA_ROOT")
    if not r:
        try:
            with open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "config.json"), encoding="utf-8") as f:
                r = json.load(f).get("data_root")
        except (OSError, ValueError):
            r = None
    return r

def instance_token(url):
    root = _root()
    if not root:
        return "", ""
    try:
        port = urlparse(url).port
    except ValueError:
        return "", ""
    if not port:
        return "", ""
    path = os.path.join(root, "okhuman-%d" % port, "auth-token")
    try:
        with open(path, "r", encoding="utf-8") as f:
            return f.read().strip(), path
    except OSError:
        return "", path

def okh_headers(url):
    tok, _ = instance_token(url)
    return {"Authorization": "Bearer " + tok} if tok else {}
