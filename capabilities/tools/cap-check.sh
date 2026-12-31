#!/bin/bash
# cap-check —— 能力条目的三条机械判据（判据与含义见 RULE.md §能力与机器解耦）
#   ①已提交的文件里没有本机绑定/运行态 ②功能层文本不出现本机 token ③读配置的代码带 config.json.example
# 用法：tools/cap-check.sh ["条目目录"…]（不给参数扫全仓；路径带空格要引号）
# 退出码：0 干净 / 1 有违规 / 2 没有可扫条目（"没扫到"不等于"干净"）
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
# 已知下界：只认带实例号的块设备/串口名；/dev/mapper/<vg-lv>、/dev/md0 这类逻辑卷名不报（词表是下限，④ 人审兜）
# 机器名模式带 (?<!border)：CSS 标准值 border-box 不是机器名（2026-12-27 cron webui 踩到；grep 因此用 -P）
TOK='(/media/[a-z]+/|/mnt/[a-z0-9]+|/home/[a-z]+/|/dev/(sd|nvme|hd|mmcblk|loop|tty)[a-z0-9]*|192\.168\.[0-9]+\.[0-9]+|192\\[.]168\\[.]|\b[a-z]+(?<!border)[-.](desktop|box)\b|\b[a-z][a-z0-9-]*-8[0-9]{3}\b|:[89][0-9]{3}\b|\bGPU ?[0-9]\b|\b[a-z0-9._-]+\.service\b)'
INC=(--include='*.md' --include='*.go' --include='*.py' --include='*.sh' --include='*.cjs' --include='*.mjs' --include='*.js' --include='*.html' --include='*.css' --include='*.yaml' --include='*.json')
EXC=(--exclude='host.md' --exclude='config.json' --exclude='config.json.example')
# SKIP 与根 .gitignore 是同一份名单的两种写法（① 的名单以 .gitignore 为准）：改一处必须同步另一处。
# 唯一有意不一致：.gitignore 里 `!**/speakerlab/{models,bin}/` 那两条例外不进 SKIP——被放行的正是 vendored 源码，本该扫。
SKIP='(^|/)(config\.json|host\.md|peer\.md)$|(^|/)(data/|venv/|__pycache__/)|(^|/)(bin|models)$|(^|/)speaker/enrollments/|\.(log|bak.*|pyc|gguf|ggml|onnx|pt|so|wav|png|jpg|mp4|zip)$'
[ $# -eq 0 ] && set -- "$root"
isrepo=0; git -C "$root" rev-parse --git-dir >/dev/null 2>&1 && isrepo=1
bad=0; n=0
while IFS= read -r m; do
  d=$(dirname "$m"); n=$((n+1)); rel=${d#"$root/"}
  hits=$(grep -rnP "$TOK" "${INC[@]}" "${EXC[@]}" "$d" 2>/dev/null \
    | grep -vE "_test\.go:[0-9]+|$SKIP")
  [ -n "$hits" ] && { printf '%s\n' "$hits" | sed "s|^$root/||"; bad=1; }
  reads=$(find "$d" -type f \( -name '*.go' -o -name '*.py' -o -name '*.sh' \) -not -path '*/venv/*' -not -path '*/.git/*' -print0 2>/dev/null \
     | xargs -0 -r grep -lE 'config\.json' 2>/dev/null)
  if [ -n "$reads" ] && [ ! -f "$d/config.json.example" ]; then
    echo "$rel: 代码（含子目录）读 config.json 但没有 config.json.example"; bad=1
  fi
  # meta.json 的时间字段只允许 created / updated_at 两个名字。出现第三种名字（updated / modified / date…）
  # ＝同一事实的第二份名字（小和 2026-12-26 审 tts：updated 与 updated_at 同值重复）。名字合法就不管有没有。
  tf=$(python3 - "$m" <<'PY'
import json,re,sys
try: d=json.load(open(sys.argv[1]))
except Exception: sys.exit(0)
bad=[k for k in d if k not in ("created","updated_at") and re.search("upd|creat|date|modif",k,re.I)]
print(",".join(sorted(bad)))
PY
)
  [ -n "$tf" ] && { echo "$rel: meta.json 的时间字段名不在允许的两个之内（只许 created / updated_at）: $tf"; bad=1; }
  # ① 的 git 检查按"被扫条目自己所在的仓"来跑，不认工具自己的仓——否则扫别处时它静默不跑，
  # 而"没跑"会被当成"干净"（同一条 fail-closed 的道理）。
  top=$(git -C "$d" rev-parse --show-toplevel 2>/dev/null)
  if [ -n "$top" ]; then
    listed=$(git -C "$top" ls-files -- "$d" 2>/dev/null)
    junk=$(printf '%s\n' "$listed" | grep -E "$SKIP")
    [ -n "$junk" ] && { printf '%s\n' "$junk" | sed 's/^/已提交里不该有: /'; bad=1; }
    printf '%s\n' "$listed" | while IFS= read -r f; do
      case "$f" in *.*) continue;; esac
      [ -f "$top/$f" ] || continue
      case "$(file -b --mime-type "$top/$f" 2>/dev/null)" in application/x-*executable*|application/x-sharedlib|application/x-archive|application/octet-stream) echo "已提交里不该有: $f（二进制，按 file 判）";; esac
    done | grep . && bad=1
  fi
done < <(find "$@" -name meta.json -not -path '*/.git/*' -not -path '*/venv/*' 2>/dev/null)
[ "$n" -eq 0 ] && { echo "扫描条目=0 → 没有可扫条目（路径或 .gitignore 不对）"; exit 2; }
echo "扫描条目=$n 结果=$([ $bad -eq 0 ] && echo 干净 || echo 有违规)"
exit $bad
