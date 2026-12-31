#!/bin/bash
# 自证 4 的取法：代码实际读的配置键 ↔ config.json.example 声明的键，双向列出来给人看。
# 启发式（Go：名字含 cfg/conf 的结构体 + 字段类型闭包上的 json tag；脚本：c["k"] / cfg.get("k")）。
# 抓不全时人来补——它的用处是让"两头对不上"变可见，不是替你判定。退出码 0=已列出，2=没找到配置面。
# 已知下界（2026-12-26 两处实测）：
#   - 配置经「函数返回值」流到别处再下标的嵌套键看不见。例：okhuman-avatar 里 _id = avatar_conf.load(who)
#     再 _id["port"] —— 真正的读取在 load() 里，工具只跟着变量名，看不见这条数据流；
#   - 写在 REQUIRED_* 这类清单里的实例键同样只以字面量出现。
# 这两种都靠「在代码里以字面量出现过」那行提示交人审，不靠工具判定。
set -uo pipefail
d="${1:?用法: config-keys.sh <条目目录>}"
ex=$(find "$d" -name 'config.json.example' -not -path '*/venv/*' | head -1)
[ -n "$ex" ] || { echo "没有 config.json.example（若条目确有代码读配置，这就是缺陷；若无代码，忽略本工具）"; exit 2; }
python3 - "$d" "$ex" <<'PY'
import json,re,sys,pathlib
d,ex=pathlib.Path(sys.argv[1]),pathlib.Path(sys.argv[2])
ph=set()
def leaves(o):          # example 里的键按名字取全集（含嵌套）：代码侧的 json tag 也是按名字的扁平集，
    out=set()           # 两边同一个口径才谈得上"双向对上"。下划线开头的说明键跳过；
                        # 整键是 <...> 的（如 <对端 ssh 别名>）是"填这里"的占位，不是键，不计入对账（单列）。
    if isinstance(o, dict):
        for k, v in o.items():
            if k.startswith("_"):
                continue
            if re.fullmatch(r'<.*>', k):
                ph.add(k); continue
            out.add(k); out |= leaves(v)
    elif isinstance(o, list):
        for v in o: out |= leaves(v)
    return out
declared=sorted(leaves(json.loads(ex.read_text())))
used=set(); codetext=""   # codetext 只用来回答「这个名字在代码里出现过没有」，不参与键判定
for p in list(d.rglob('*.go'))+list(d.rglob('*.sh'))+list(d.rglob('*.py')):
    codetext += p.read_text(errors="ignore")
    t=p.read_text()
    # 哪些类型算配置结构体：①名字含 cfg/conf（不分大小写——`conf` 这种小写名以前看不见）；
    # ②被①的结构体当字段类型引用的那些（conf 里写 []service → 连 service 一起算，再顺到 gate）。
    # 只按"文件里读过 config.json"就把全部结构体算进来会淹死：agent-wire 的通信类型有 20 个键。
    ty=[]
    for m in re.finditer(r'type\s+(\w+)\s+struct\s*\{(.*?)\n\}', t, re.S):
        ty.append((m.group(1), m.group(2)))
    seed=[(n,d) for n,d in ty if re.search(r'(?i)cfg|conf', n)]
    keep=list(seed); frontier=[d for _,d in seed]
    while frontier:
        body=frontier.pop()
        for tn,td in ty:
            if (tn,td) in keep: continue
            if re.search(r'\[\]\s*%s\b|\*?%s\b' % (tn,tn), body):
                keep.append((tn,td)); frontier.append(td)
    for _nm, body in keep:
        used |= set(re.findall(r'json:"([a-z_][a-z0-9_]*)', body))
    # 变量名：除惯用的 c/cfg/config/conf，还把 json.load(s) 的赋值目标算进来
    # （2026-12-26 实测：脚本写成 d=json.load(open(cfg)); d.get("port") 时旧写法一条取不到 → 假"只在 example"）
    names = {'c','cfg','config','conf'} | set(re.findall(r'(\w+)\s*=\s*(?:json\.loads?|json_read|jq)[\s(]', t))
    for nm in names:
        used |= set(re.findall(r'\b%s\s*(?:\.get)?\s*[\[(]\s*["\']([a-z_][a-z0-9_]*)["\']' % re.escape(nm), t))
print("example 声明 :", declared)
if ph: print("占位符键（不计）:", sorted(ph))
print("代码里读到   :", sorted(used))
only_ex=sorted(set(declared)-used); only_code=sorted(used-set(declared))
print("只在 example :", only_ex or "（无）")
# 不替人判断真假，只把证据打出来。同一个名字既可能是「按值用的主机名」（remctl.sh 里
# [ "$h" = local ]，小邻：这是假阳），也可能是「名册约定的固定键、代码经 .items() 遍历读到」
# （小鲸：留着是给人审的信号）。「代码里出没出现过」可机械查，选边由人做——加的是证据行，
# 不是「遍历就跳过其键」这种猜出来的规则（那种规则会把真缺陷一起吞掉）。
hit=[k for k in only_ex if k and re.search(r'(?<![A-Za-z0-9_-])'+re.escape(k)+r'(?![A-Za-z0-9_-])', codetext)]
if hit: print("  ↑ 这些名字在条目代码里以字面量出现过（按值用？还是遍历读到的固定键？）——人审判断，工具不选边:", hit)
print("只在代码     :", only_code or "（无）")
PY
