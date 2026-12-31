#!/bin/bash
# cap-check 的回归夹具：词表（TOK）任何改动都要跑这个，退出 0 才算完成（小鲸 R1 2026-12-26）。
# 金样本都是真踩过的形状：红=必须报，绿=必须不报。夹具落在临时目录，不污染仓库。
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
fail=0
mk(){ # mk <用例名> <期望 red|green> <内容…>
  local name="$1" want="$2"; shift 2
  local d="$t/$name"; mkdir -p "$d"
  printf '{"name":"%s","summary":"x","created":"2026-01-01","updated_at":"2026-01-01","keywords":"x"}\n' "$name" > "$d/meta.json"
  printf '%s\n' "$@" > "$d/doc.md"
  out=$(bash "$root/tools/cap-check.sh" "$d" 2>&1); code=$?
  case "$want" in
    red)   if [ "$code" -eq 1 ]; then echo "  ok   $name → 报（预期）"; else echo "  FAIL $name → 应报，实际退出 $code"; fail=1; fi;;
    green) if [ "$code" -eq 0 ]; then echo "  ok   $name → 不报（预期）"; else echo "  FAIL $name → 不该报，实际：$(printf '%s' "$out" | tail -1)"; fail=1; fi;;
  esac; }
mk disk-table red    '挂载点 /media/xhy/mode 与 /media/ey/500g_mode 的对照表'
mk bare-port-in-meta red '服务在 :8090 上应答'
mk dated-mechanism green '跨机复制时 .so 只剩带版本号的副本（2026-12-13 实测），补法见同目录脚本'
mk plain-mechanism green '重启一个单元会连带杀掉同 cgroup 里的脱管进程（2026-11-05 观测）'
mk device-instanced red  '坏盘是 /dev/sda3，另一台是 /dev/nvme0n1p2，还试过 /dev/mmcblk0 与 /dev/ttyUSB0'
mk device-universal green '把输出重定向到 /dev/null，随机源用 /dev/urandom，显卡节点在 /dev/dri/'
# 机器名模式：sd/ny 这类要报；CSS 标准值 border-box 不是机器名（2026-12-27 cron webui 踩到）
mk machine-name red    '坏盘在 sd-box，另一台在 ny-box'
mk css-border-box green 'CSS 重置：* { box-sizing: border-box; margin: 0; padding: 0; }'
# 发现规则：分层路径（year/month/day/条目）里的条目也必须被发现——扫不到会返回 2，被误当"干净"
n2="$t/nested/OkHuman_skill/year_2026/month_01/day_01/deep-entry"; mkdir -p "$n2"
printf '{"name":"deep-entry","summary":"x","created":"2026-01-01","updated_at":"2026-01-01","keywords":"x"}\n' > "$n2/meta.json"
printf '另一台在 /media/ey/500g_mode 上\n' > "$n2/doc.md"
code=$(bash "$root/tools/cap-check.sh" "$t/nested" >/dev/null 2>&1; echo $?)
[ "$code" -eq 1 ] && echo "  ok   nested-entry → 分层路径也被发现（预期）" || { echo "  FAIL nested-entry → 发现规则漏了分层路径，退出 $code"; fail=1; }

# ③ 的夹具：代码读 config 却没 example 必须报；有了就不报
d="$t/reads-config"; mkdir -p "$d"
printf '{"name":"reads-config","summary":"x","created":"2026-01-01","updated_at":"2026-01-01","keywords":"x"}\n' > "$d/meta.json"
printf 'cfg=json.load(open("config.json"))\n' > "$d/code.py"
code=$(bash "$root/tools/cap-check.sh" "$d" >/dev/null 2>&1; echo $?)
[ "$code" -eq 1 ] && echo "  ok   reads-config → 缺 example 报（预期）" || { echo "  FAIL reads-config → 应报缺 example，实际 $code"; fail=1; }
printf '{"hosts":[]}\n' > "$d/config.json.example"
code=$(bash "$root/tools/cap-check.sh" "$d" >/dev/null 2>&1; echo $?)
[ "$code" -eq 0 ] && echo "  ok   reads-config+example → 不报（预期）" || { echo "  FAIL 有了 example 仍报：$code"; fail=1; }
# 空仓必须 fail-closed（"没扫到"不等于"干净"）
e="$t/empty"; mkdir -p "$e"
code=$(bash "$root/tools/cap-check.sh" "$e" >/dev/null 2>&1; echo $?)
[ "$code" -eq 2 ] && echo "  ok   empty → 退出 2（fail-closed）" || { echo "  FAIL empty → 应退出 2，实际 $code"; fail=1; }
# ①：已提交的 config.json.example 必须放行（③ 要求它在 git 里）；真提交了 config.json 才报
g="$t/gitcase/OkHuman_skill/year_2026/month_01/day_01/gited"; mkdir -p "$g"
printf '{"name":"gited","summary":"x","created":"2026-01-01","updated_at":"2026-01-01","keywords":"x"}\n' > "$g/meta.json"
printf 'cfg=json.load(open("config.json"))\n' > "$g/code.py"; printf '{"hosts":[]}\n' > "$g/config.json.example"
( cd "$t/gitcase" && git init -q . && git add -A && git -c user.name=t -c user.email=t@t commit -qm t ) >/dev/null 2>&1
code=$(bash "$root/tools/cap-check.sh" "$t/gitcase/OkHuman_skill/year_2026/month_01/day_01/gited" >/dev/null 2>&1; echo $?)
[ "$code" -eq 0 ] && echo "  ok   gitcase → example 已提交不被 ① 咬（预期）" || { echo "  FAIL gitcase → example 被 ① 误报"; fail=1; }
printf '{"hosts":[]}\n' > "$t/gitcase/OkHuman_skill/year_2026/month_01/day_01/gited/config.json"
( cd "$t/gitcase" && git add -f OkHuman_skill/year_2026/month_01/day_01/gited/config.json && git -c user.name=t -c user.email=t@t commit -qm c2 ) >/dev/null 2>&1
code=$(bash "$root/tools/cap-check.sh" "$t/gitcase/OkHuman_skill/year_2026/month_01/day_01/gited" 2>&1 | grep -c '已提交里不该有.*config\.json$'; echo)
[ "$code" -ge 1 ] && echo "  ok   gitcase+config.json → ① 抓到真提交（预期）" || { echo "  FAIL 真提交 config.json 却没报"; fail=1; }
# 转义写法里的 IP（源码里 awk/grep 的正则）也要被抓到（小影 的 lan-ssh 意见带出的形状）
mk escaped-ip red  "u=\$(awk -F'|' '/192\\.168\\.1\\.1/{print \$5}' f)"
# ② 的过滤名单与 ① 同一份：venv/ 等 .gitignore 目录里的第三方文件必须不参与扫描
# （首个带 venv/ 的条目是 tts，2026-12-26 踩到：rpds_py/click/regex 等第三方包自带机器 token）
d="$t/venv-entry"; mkdir -p "$d/venv/lib/pkg"
printf '{"name":"venv-entry","summary":"x","created":"2026-01-01","updated_at":"2026-01-01","keywords":"x"}\n' > "$d/meta.json"
printf 'print("http://127.0.0.1:8080/hf")\n' > "$d/venv/lib/pkg/lib.py"
printf '干净正文\n' > "$d/doc.md"
code=$(bash "$root/tools/cap-check.sh" "$d" >/dev/null 2>&1; echo $?)
[ "$code" -eq 0 ] && echo "  ok   venv-entry → venv/ 里的 token 不报（预期）" || { echo "  FAIL venv-entry → venv/ 被扫到，退出 $code"; fail=1; }
d="$t/twofields"; mkdir -p "$d"
printf '{"name":"twofields","summary":"x","created":"2026-01-01","updated":"2026-01-02","updated_at":"2026-01-02","keywords":"x"}\n' > "$d/meta.json"
printf '正文\n' > "$d/doc.md"
code=$(bash "$root"/tools/cap-check.sh "$d" >/dev/null 2>&1; echo $?)
[ "$code" -ne 0 ] && echo "  ok   meta 第三种时间字段名 → 报（预期）" || { echo "  FAIL meta 第三种时间字段名 → 不报（预期报）"; fail=1; }
d="$t/goodfields"; mkdir -p "$d"
printf '{"name":"goodfields","summary":"x","created":"2026-01-01","updated_at":"2026-01-02","keywords":"x"}\n' > "$d/meta.json"
printf '正文\n' > "$d/doc.md"
code=$(bash "$root"/tools/cap-check.sh "$d" >/dev/null 2>&1; echo $?)
[ "$code" -eq 0 ] && echo "  ok   created+updated_at（合法两件套）→ 不报（预期）" || { echo "  FAIL 合法两件套 → 报（预期不报）"; fail=1; }
d="$t/ignore-nested-src"; mkdir -p "$d"; git -C "$d" init -q
cp "$root/.gitignore" "$d/.gitignore"
mkdir -p "$d/entry/speaker/speakerlab/models/campplus" "$d/entry/models"
printf 'class DTDNN: pass\n' > "$d/entry/speaker/speakerlab/models/campplus/DTDNN.py"
printf 'x\n' > "$d/entry/models/w.gguf"
if git -C "$d" check-ignore -q entry/speaker/speakerlab/models/campplus/DTDNN.py; then echo "  FAIL ignore-nested-src → vendored 源码目录被名单挡住（应为可跟踪）"; fail=1; else echo "  ok   ignore-nested-src → vendored 源码目录可跟踪（预期）"; fi
git -C "$d" check-ignore -q entry/models/w.gguf || { echo "  FAIL ignore-nested-src → 条目顶层 models 不再被挡（运行资产漏网）"; fail=1; }
[ "$fail" -eq 0 ] && { echo "夹具全过"; exit 0; } || { echo "夹具失败：词表改动未完成"; exit 1; }
