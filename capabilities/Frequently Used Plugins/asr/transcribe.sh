#!/bin/bash
# 只转写一个音频文件，不拉起整套语音对话：./transcribe.sh speech.wav
# 用法: ./transcribe.sh <音频文件> [语言=Chinese]
# 音频要求：16 kHz 单声道最佳（wav/flac/mp3/ogg 均可，llama-server 内部解码）
f=$(realpath "$1" 2>/dev/null) || { echo "用法: $0 <音频文件>"; exit 1; }   # 下面要 cd 到插件目录，路径必须先转绝对（否则服务端收到相对路径 → 返回空文本，不报错）
cd "$(dirname "$0")"
CFG="config.json"
[ -f "$CFG" ] || { echo "config.json 没找到（必填键见同目录 config.json.example）"; exit 4; }
PORT=$(python3 -c "import json;print(json.load(open('config.json')).get('port',''))" 2>/dev/null)
HOST=$(python3 -c "import json;print(json.load(open('config.json')).get('host',''))" 2>/dev/null)
NAME=$(python3 -c "import json;print(json.load(open('config.json')).get('model_name',''))" 2>/dev/null)
[ -n "$PORT" ] && [ -n "$HOST" ] && [ -n "$NAME" ] || { echo "config.json 缺键: port/host/model_name（见 config.json.example）"; exit 4; }
# 语言默认 Chinese（与 voice-chat 调用一致），可传 English / auto 覆盖
LANG="${2:-Chinese}"
curl -s --max-time 180 "http://$HOST:$PORT/v1/audio/transcriptions" \
    -F "file=@$f" -F "model=$NAME" -F "language=$LANG" | python3 -c '
import sys,json,re
raw=sys.stdin.read()
try: t=json.loads(raw).get("text","")
except Exception: print(raw); raise SystemExit
m=re.search(r"<asr_text>(.*)$", t, re.S)     # 模型输出带 <asr_text> 前缀，剥掉
print((m.group(1) if m else t).strip())'
