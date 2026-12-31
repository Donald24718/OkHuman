#!/bin/bash
# 启动 TTS 常驻服务（Kokoro-82M）。模型在后台加载，就绪前 /health 返回 ok:false
# 服务参数（port/host/voice/outdir）由 server.py 自己从本目录 config.json 读
# （键名以 config.json.example 为准）；缺配置时代码明确报错退出 4。
set -e
cd "$(dirname "$0")"; HERE="$(pwd)"
CFG="$HERE/config.json"
[ -f "$CFG" ] || { echo "[tts] 没找到 $CFG（键名见同目录 config.json.example）"; exit 4; }
PORT=$(python3 -c "import json;print(int(json.load(open('$CFG'))['port']))" 2>/dev/null) || { echo "[tts] config.json 里没有 port"; exit 4; }
HOST=$(python3 -c "import json;print(json.load(open('$CFG')).get('host','127.0.0.1'))" 2>/dev/null) || HOST=127.0.0.1
if curl -s --max-time 2 "http://$HOST:$PORT/health" >/dev/null 2>&1; then
  echo "[tts] 已在运行 (http://$HOST:$PORT)"; exit 0
fi
nohup "$HERE/venv/bin/python" "$HERE/server.py" > /tmp/tts_plugin.log 2>&1 &
echo "[tts] 启动中 :$PORT（模型加载约 5-15 秒）"
for i in $(seq 1 120); do
  curl -s --max-time 2 "http://$HOST:$PORT/health" 2>/dev/null | grep -q '"ok": *true' && { echo "[tts] ✓ 就绪 pid $(pgrep -f "tts/server.py" | head -1)"; exit 0; }
  sleep 1
done
echo "[tts] ✗ 120 秒未就绪，看 /tmp/tts_plugin.log"; tail -5 /tmp/tts_plugin.log | sed 's/^/    /'; exit 1
