#!/usr/bin/env bash
# 幂等起 SOCKS5 隧道：已在听就什么都不做。机器值全部来自本目录上一级的 config.json（缺了就报错退出）。
# 用法: scripts/start-tunnel.sh [config 路径]；退出码 0 在听 / 1 起不来 / 4 配置缺失
set -uo pipefail
cfg="${1:-$(cd "$(dirname "$0")/.." && pwd)/config.json}"
[ -f "$cfg" ] || { echo "找不到配置：$cfg —— 照同目录 config.json.example 建一份（键名以 example 为准）"; exit 4; }
JUMP=$(python3 -c "import json,sys;d=json.load(open(sys.argv[1]));print(d.get('jump_host_alias',''))" "$cfg")
PORT=$(python3 -c "import json,sys;d=json.load(open(sys.argv[1]));print(d.get('socks_port',''))" "$cfg")
PVP=$(python3 -c "import json,sys;d=json.load(open(sys.argv[1]));print(d.get('probe_via_proxy',''))" "$cfg")
LOG=$(python3 -c "import json,sys;d=json.load(open(sys.argv[1]));print(d.get('log_file',''))" "$cfg")
for kv in "jump_host_alias=$JUMP" "socks_port=$PORT" "probe_via_proxy=$PVP" "log_file=$LOG"; do
  [ -n "${kv#*=}" ] || { echo "配置缺键：${kv%%=*}（照 config.json.example 补全）"; exit 4; }
done
listening() { ss -ltn 2>/dev/null | grep -q "127.0.0.1:$PORT "; }
if listening; then echo "tunnel already up on $PORT"; exit 0; fi
setsid ssh -N -D "$PORT" -o BatchMode=yes "$JUMP" < /dev/null > "$LOG" 2>&1 &
sp=$!
# 握手要多久不可预知（实测见过 >4s）：轮询到端口在听为止，别用固定 sleep——固定秒数在慢网下误报失败，
# 还会留下一个不绑口的 ssh 白占跳板机一个会话。ssh 自己先死了就立刻退出，不空等满上限。
for i in $(seq 1 50); do
  listening && break
  kill -0 "$sp" 2>/dev/null || break
  sleep 0.4
done
if ! listening; then
  kill "$sp" 2>/dev/null; sleep 0.5; listening || kill -9 "$sp" 2>/dev/null
  echo "FAILED to start; 日志尾："; tail -5 "$LOG"; exit 1
fi
echo "tunnel up on $PORT"
out=$(curl -s -m 20 --socks5-hostname "127.0.0.1:$PORT" -o /dev/null -w "%{http_code}|%{time_total}" "$PVP"); rc=$?
code=${out%%|*}; t=${out##*|}
# 判据是「有没有拿到 HTTP 状态码」，不是 curl 的退出码：慢链路常常 200 已回、正文没下完就撞 -m（rc=28），
# 这时隧道是好的。拿不到状态码才算探测不通。
if printf '%s' "$code" | grep -qE '^[23]'; then
  [ "$rc" -eq 0 ] && echo "via proxy: $code in ${t}s" || echo "via proxy: $code（正文没下完，curl rc=$rc）——隧道可用"
  exit 0
fi
echo "隧道在听，但探测不通（curl rc=$rc http=${code:-无}）——给 exit 3，别当成隧道起不来"
exit 3
