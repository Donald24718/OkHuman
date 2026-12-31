#!/bin/bash
# nxguard.sh — 跑命令期间临时断开所有已连接的 NoMachine 会话。
# 背景更新（2026-09-13 晚，二次排查后）：原以为的根因"NoMachine 光标同步"已被实测洗清
#   （strace nxnode：空闲只发 30s Ping，零 X 写入零指针同步；指针全程零漂移）。
#   真正根因 = 别的最大化窗口（Thunar）盖住点击点 + xfwm4 windowactivate 置顶延迟，
#   详见 LESSONS.md。本脚本降级为备而不用（用户客户端真在动鼠标时可临时用）。
# 用法: nxguard.sh <命令...>
# 例:   nxguard.sh "<本条目 xusectl 位置>" click 48 29  # /usr/NX 不存在或无已连接会话时走「无会话，直接执行」分支
# 口令：env NX_SUDO_PASSWORD 优先，否则读本目录 config.json 的 sudo_password（键以 config.json.example 为准）
set -u
CFG="$(cd "$(dirname "$0")" && pwd)/config.json"
PW=${NX_SUDO_PASSWORD:-}
if [ -z "$PW" ] && [ -f "$CFG" ]; then
  PW=$(python3 - "$CFG" <<'PY'
import json, sys
try:
    print(json.load(open(sys.argv[1])).get("sudo_password", ""))
except Exception:
    print("")
PY
)
fi
if [ -z "$PW" ]; then
  echo "NoMachine sudo 口令缺失：env NX_SUDO_PASSWORD 或 config.json 的 sudo_password（键以 config.json.example 为准）" >&2
  exit 2
fi
NX=/usr/NX/bin/nxserver
run() { echo "$PW" | sudo -S bash -c "$NX $*" 2>/dev/null; }

mapfile -t SIDS < <(run --list | awk 'NF>=5 && $1!="Display" && $1!~/^-+/ && $3!="-" {print $4}')
if [ ${#SIDS[@]} -eq 0 ]; then
  echo "(无已连接的 NoMachine 会话，直接执行)"
  exec "$@"
fi
for s in "${SIDS[@]}"; do run --disconnect --session "$s"; done
echo "已断开 NoMachine 会话: ${SIDS[*]}"
"$@"
rc=$?
for s in "${SIDS[@]}"; do run --resume --session "$s"; done
echo "已恢复 NoMachine 会话"
exit $rc
