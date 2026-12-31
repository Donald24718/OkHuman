#!/bin/bash
cd "$(dirname "$0")"
pkill -f "$(pwd)/server.py" && echo "[tts] 已停止" || echo "[tts] 本来就没在跑"
