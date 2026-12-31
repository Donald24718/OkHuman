#!/usr/bin/env bash
# 本机绑定齐不齐：功能层引用了 host.md / 带了 config.json.example 的条目，本 clone 里有没有那两份。
# 全绿而本机缺这两份 = 这条能力在这台是死的，cap-check 不会发现（协议 §议定后）。
# 用法: hostmd-check.sh [条目目录…]  默认扫当前 clone 的 HEAD。
# 退出码: 0 齐 / 1 有缺 / 2 没有可检查的条目（fail-closed）
set -uo pipefail
top=$(git rev-parse --show-toplevel 2>/dev/null) || { echo "不在 git 仓里"; exit 2; }
cd "$top"
# 名册一律走数组，不做 word-split：条目路径可以含空格。
# Frequently Used Plugins/agent-wire 被拆成三截 → meta.json 判定全失败 → 该条目不进检查也不报错，
# 总数还"看着正常"（小和 实测，比 N=0 更隐蔽：少的是总数本身）。
entries=()
if [ $# -gt 0 ]; then
  for a in "$@"; do entries+=("${a%/}"); done
else
  while IFS= read -r e; do entries+=("$e"); done < <(git ls-tree -r --name-only HEAD | sed -n 's#\(.*\)/meta\.json$#\1#p' | sort -u)
fi
n=0; miss=0
for e in "${entries[@]}"; do
  [ -f "$e/meta.json" ] || continue   # 与 cap-check 同一个发现键：没有 meta.json 的不是条目
  n=$((n+1)); bad=""
  if git grep -q -I 'host\.md' HEAD -- "$e" 2>/dev/null; then
    [ -f "$e/host.md" ] || bad="$bad host.md"
  fi
  # 不用 `git ls-tree | grep -q`：pipefail 下 grep -q 首中即退 → 上游 git 吃 SIGPIPE → 管线返回 141
  # ＝「带了 example 必须有 config.json」这半从来没在跑（小和 2026-12-27 照出；A/B：把 cron/config.json 挪走，旧版仍报"本机齐"）。
  if git cat-file -e "HEAD:$e/config.json.example" 2>/dev/null; then
    [ -f "$e/config.json" ] || bad="$bad config.json"
  fi
  if [ -n "$bad" ]; then miss=$((miss+1)); printf '%s  本机缺:%s\n' "$e" "$bad"; else printf '%s  本机齐\n' "$e"; fi
done
echo "检查条目=$n 缺=$miss"
[ "$n" -eq 0 ] && { echo "没有可检查的条目（分支没 checkout？路径不对？）"; exit 2; }
[ "$miss" -gt 0 ] && exit 1; exit 0
