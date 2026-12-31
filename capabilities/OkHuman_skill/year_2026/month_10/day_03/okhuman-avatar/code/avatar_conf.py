#!/usr/bin/env python3
"""身份参数的取法：端口 / 主色 / 等宽字体绝对路径 —— 这三样是机器绑定的，不进 git。

键名以条目根的 `config.json.example` 为准（那份在 git 里）。缺文件、缺键、字体不存在都当场报错退出，
**不静默用一组默认名册**——用默认名册＝各家画成同一个人也没人发现。

各家脚本顶部这样接（`<谁>` 就是它自己所在的目录名）：

    import os, sys
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from avatar_conf import load
    _id = load(os.path.basename(os.path.dirname(os.path.abspath(__file__))))
    PORT, MAIN, FONT = _id["port"], _id["primary_rgb"], _id["font"]      # 小九那家叫 PRIMARY，随各家的名字接

设计常量（底色 #0E1116、青绿点 #3FB8A0、开环半径、扫描线步长…）**不进配置**：它们是家族规范本身，
每台一样；进配置就会漂。见 `SPEC.md`。
"""
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REQUIRED_TOP = ["monospace_font"]
REQUIRED_INSTANCE = ["who", "port", "primary_hex"]


def _die(msg):
    print("错误: " + msg, file=sys.stderr)
    sys.exit(4)          # 4 = 配置缺失/不对（与 use 类文档一致；不是绘图失败）


def _find_conf():
    d = HERE
    for _ in range(4):   # code/ → 条目根 → 再上两层，够找；不无限上溯
        d = os.path.dirname(d)
        p = os.path.join(d, "config.json")
        if os.path.isfile(p):
            return p
    return None


def load(who):
    """按目录名取那一位的身份参数：{port, primary_hex, primary_rgb, font}。"""
    path = _find_conf()
    if path is None:
        ex = os.path.join(os.path.dirname(HERE), "config.json.example")
        _die("找不到 config.json（会从 %s 往上两层找）——照 %s 建一份：这台的名册不进 git" % (HERE, ex))
    try:
        with open(path, encoding="utf-8") as f:
            c = json.load(f)
    except json.JSONDecodeError as e:
        _die("config.json 读不了（%s）：%s" % (path, e))
    for k in REQUIRED_TOP:
        if k not in c:
            _die("config.json 缺键 %s（键名以 config.json.example 为准）" % k)
    font = c["monospace_font"]
    if not os.path.isfile(font):
        _die("config.json 的 monospace_font 指向的字体不存在：%s —— 换成本机实际存在的等宽字体路径" % font)
    insts = c.get("instances")
    if not isinstance(insts, list) or not insts:
        _die('config.json 缺 instances[]（每个实例一条：{"who","port","primary_hex"}）')
    hit = [i for i in insts if i.get("who") == who]
    if not hit:
        _die("config.json 的 instances[] 里没有 who=%s；这台有哪位：看 host.md 的名册" % who)
    i = hit[0]
    for k in REQUIRED_INSTANCE:
        if k not in i:
            _die('instances[] 里 who=%s 那条缺键 %s' % (who, k))
    port, hexv = str(i["port"]), str(i["primary_hex"])
    if not re.fullmatch(r"\d{4}", port):
        _die("who=%s 的 port 不是四位数字：%s" % (who, port))
    m = re.fullmatch(r"#?([0-9a-fA-F]{6})", hexv)
    if not m:
        _die("who=%s 的 primary_hex 不是 #RRGGBB：%s" % (who, hexv))
    h = m.group(1)
    return {"port": port,
            "primary_hex": "#" + h.upper(),
            "primary_rgb": tuple(int(h[n:n + 2], 16) for n in (0, 2, 4)),
            "font": font}
