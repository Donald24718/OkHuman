#!/bin/bash
# 自证 5「引用落点」的取法：正文里所有「见 X」式的引用，在新仓解析不解析得到。
# 只扫**引用语**（见/详见/参见/参考/照/按/读 + 紧跟的路径），不扫流程叙述里的运行时产物
# （edl.json、clips/shotNN.mp4 这类是被生成/消费的文件，不是落点）——那是这条判据的原话范围。
# 它只给证据不改判定：解析不到可能是真悬空，也可能指上游仓/旧语料/尚未合并的条目（那时该按
# 协议写成「若本仓尚无该条目…」）。退出码 0=已列出（含 0 条），2=没找到可扫的正文。
# 已知下界（都实测过，别把它当干净）：
#   - host.md / peer.md 不扫：各台的本机表，里面写运行资产实名正是它的职责（自证 3 要的取法）。
#   - **把脚本当实体来谈**不报。例：tts 的「`align.py` 的『每段含 ≥60ms 音节核』直接配不出嘴」——那是小和 读出来的，
#     不是工具报的。要覆盖这类就得把每个 .py 名字都当引用，在 hegel/comfyui 上会刷 20+ 行主审已经判过的流程文件，不划算。
#   - 命令式落点（`python3 foo.py`）也不扫：main 上只有 6 处、一半是 /tmp/x.sh 这种占位，加了不值。
#   - markdown 链接 [x](path) 不解析。
#   - 引用「不进 git 的本机文件」（config.json / host.md / peer.md / auth-token）**不算悬空，单列一行**——
#     它们是各台磁盘上该有、但 git archive 解出来的树里必无的东西，那是 hostmd-check 的职责。
#     这条是小黑 在人造根下跑 voice-chat 时照出的假报（deps.md「名册见 host.md」）。
set -uo pipefail
d="${1:?用法: ref-check.sh <条目目录>}"
root=$(cd "$(dirname "$0")/.." && pwd)
[ -d "$d" ] || { echo "没有这个目录：$d"; exit 2; }
python3 - "$d" "$root" <<'PY'
import re, sys, pathlib, subprocess
entry, root = pathlib.Path(sys.argv[1]).resolve(), pathlib.Path(sys.argv[2]).resolve()
have = set()
try:
    have |= {l for l in subprocess.run(['git','-C',str(root),'ls-tree','-r','--name-only','HEAD'],
               capture_output=True,text=True,timeout=60).stdout.splitlines() if l}
except Exception: pass
for p in root.rglob('*'):
    if p.is_file() and 'venv' not in p.parts and '.git' not in p.parts:
        have.add(str(p.relative_to(root)))
mids = {h.split('/')[-1] for h in have}

PATH = r'[A-Za-z0-9_./\-\u4e00-\u9fff]+\.(?:md|json|yaml|toml|py|sh|go|js)'
# 一个引用语常带一串并列落点（「见 a.md 与 b.py」），所以引用语后面连着吃，直到句子断开。
REF = re.compile(r'(?:见|详见|参见|参考|按照|照|读|原值在|位于|落到|写在|出自)'
                  r'\s*[`"“『]?\s*((?:' + PATH + r')(?:\s*(?:、|,|，|与|和|及)\s*[`"“』]?\s*(?:' + PATH + r'))*)')
EXT_ONLY = re.compile(r'^\.')
hits, local, scanned = [], [], 0
for md in sorted(entry.rglob('*.md')):
    if 'venv' in md.parts or md.name in ('host.md','peer.md'):
        continue
    scanned += 1
    text = md.read_text(encoding='utf-8', errors='replace')
    for m in REF.finditer(text):
        for tok in re.split(r'\s*(?:、|,|，|与|和|及)\s*', m.group(1)):   # 不在 / 处切：那是路径的一部分
            tok = tok.strip('`”』 ')
            if EXT_ONLY.match(tok) or tok.split('.')[0] == '':
                continue
            # 相对引用先按「含这条引用的那个文件自己的目录」解析——把整棵树当参数传进来时，
            # 条目内的 `LESSONS.md` 在参数根下不存在，只有同目录解析才成立（2026-12-27 在 小黑 的 qq-channel 上照出的假报）。
            if (md.parent / tok).is_file() or (entry / tok).is_file() or (root / tok).is_file() or any(h == tok or h.endswith('/'+tok) for h in have):
                continue
            # 引用「不进 git 的本机文件」不算悬空：git archive 解出来的树里本来就没有它们，
            # 而各台真实 clone 的磁盘上该有——那是 hostmd-check 的职责，不是这里的。
            if tok.split('/')[-1] in ('config.json', 'host.md', 'peer.md', 'auth-token'):
                local.append((str(md.relative_to(entry)), text[:m.start()].count('\n')+1, tok))
                continue
            kind = '同名文件在别处（路径写法该修）' if tok.split('/')[-1] in mids else '仓里没有同名文件'
            hits.append((str(md.relative_to(entry)), text[:m.start()].count('\n')+1, tok, kind))
print('条目=%s  扫的正文=%d' % (entry.name, scanned))
seen=set(); n=0
for f,l,t,k in hits:
    if t in seen: continue
    seen.add(t); n+=1
    print('  %s:%d  %s  ← %s' % (f,l,t,k))
seen2 = set()
for f,l,t in local:
    if t in seen2: continue
    seen2.add(t)
    print('  （本机文件，不进 git，不算悬空）%s:%d  %s' % (f,l,t))
print('引用不解析=%d（0 不等于没有悬空引用，见头部下界）' % n)
PY
