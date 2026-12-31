#!/bin/bash
# 只合成一句话，不拉起语音对话：./say.sh "要念的文本" [输出wav路径]
# 服务没起时会自动拉起（首次加载模型约 5-15 秒）
[ -n "$1" ] || { echo "用法: $0 <文本> [输出.wav]"; exit 1; }
cd "$(dirname "$0")"
CFG="config.json"
[ -f "$CFG" ] || { echo "✗ 没找到 $CFG（键名见同目录 config.json.example）"; exit 4; }
read -r PORT HOST < <(python3 -c "import json;c=json.load(open('$CFG'));print(int(c['port']),c.get('host','127.0.0.1'))") \
  || { echo "✗ config.json 读不出 port"; exit 4; }
OUT="${2:-/tmp/tts_say_$(date +%s).wav}"
curl -s --max-time 2 "http://$HOST:$PORT/health" >/dev/null 2>&1 || ./start.sh >/dev/null 2>&1
code=$(curl -s -o "$OUT" -w '%{http_code}' --max-time 300 \
  -X POST "http://$HOST:$PORT/tts" -H 'Content-Type: application/json' \
  -d "{\"text\":$(python3 -c 'import json,sys;print(json.dumps(sys.argv[1]))' "$1"),\"format\":\"wav\"}")
[ "$code" = "200" ] && echo "$OUT" || { echo "✗ HTTP $code"; head -c 200 "$OUT"; exit 1; }
