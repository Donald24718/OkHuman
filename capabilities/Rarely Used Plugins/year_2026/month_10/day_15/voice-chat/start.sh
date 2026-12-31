#!/bin/bash
# 启动语音闭环（OkHuman 插件 voice-chat，全自包含，无外部项目依赖）：
#   声纹门控 + ASR（asr 插件）+ voice_loop（内部拉起 tts 插件的 serve）
set -e
cd "$(dirname "$0")"
HERE="$(pwd)"

PY="$HERE/venv/bin/python"

# ── 配置（缺文件/缺必需键 → 退出 4，键以 config.json.example 为准）──
if [ ! -f config.json ]; then
  echo "[start] config.json 缺失：键以本目录 config.json.example 为准" >&2
  exit 4
fi
CFG_GET() { "$PY" -c 'import json,sys;print(json.load(open("config.json")).get(sys.argv[1]) or "")' "$1" 2>/dev/null || echo ""; }
OKHUMAN_URL="$(CFG_GET okhuman_url)";   [ -n "$OKHUMAN_URL" ] || { echo "[start] config.json 缺 okhuman_url" >&2; exit 4; }
DATA_ROOT="$(CFG_GET data_root)";       [ -n "$DATA_ROOT" ]   || { echo "[start] config.json 缺 data_root" >&2; exit 4; }
GATE_URL="$(CFG_GET gate_url)";         [ -n "$GATE_URL" ]   || { echo "[start] config.json 缺 gate_url" >&2; exit 4; }
ASR_URL="$(CFG_GET asr_url)";           [ -n "$ASR_URL" ]   || { echo "[start] config.json 缺 asr_url" >&2; exit 4; }
WEBUI_PORT="$(CFG_GET webui_port)";     [ -n "$WEBUI_PORT" ] || { echo "[start] config.json 缺 webui_port" >&2; exit 4; }
export OKHUMAN_DATA_ROOT="$DATA_ROOT"
GATE_PORT="$(printf '%s' "$GATE_URL" | sed -n 's/.*:\([0-9]\{1,5\}\).*/\1/p')"
export VOICE_GATE_PORT="$GATE_PORT"
ASR_PORT="$(printf '%s' "$ASR_URL" | sed -n 's/.*:\([0-9]\{1,5\}\).*/\1/p')"

# ── OkHuman 实例（agent 腿，解耦契约：只走 HTTP）──
# 实例带鉴权（2026-12-25 起只认 Bearer）：令牌按端口现取 <数据目录根>/okhuman-<端口>/auth-token。
# 探测必须带它，否则实例明明在跑也会被报成"不可达"；连不上与 401 分开报（后者是我这边的问题）。
_okh_port="$(printf '%s' "$OKHUMAN_URL" | sed -n 's/.*:\([0-9]\{1,5\}\).*/\1/p')"
_okh_file="${DATA_ROOT}/okhuman-${_okh_port}/auth-token"
_okh_hdr=()
[ -n "$_okh_port" ] && [ -f "$_okh_file" ] && _okh_hdr=(-H "Authorization: Bearer $(cat "$_okh_file")")
# `|| true`：连不上时 curl 以 7 退出，这个脚本开头有 `set -e`，不加就会整段 start.sh 停在这儿，
# "不可达"那句和后面的声纹门控/ASR/voice_loop 都到不了（小和实测 exit=7）。失败时 -w 已经写了 000。
_okh_code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "${_okh_hdr[@]}" "$OKHUMAN_URL/health" 2>/dev/null || true)"
case "$_okh_code" in
  000|"") echo "[start] ⚠ OkHuman 不可达 ($OKHUMAN_URL)——语音轮次会逐次报错重试，先把它拉起来" ;;
  401|403) echo "[start] ⚠ OkHuman 在跑，但我这份令牌不对/没取到（试过：$_okh_file）——语音轮次会一路 401" ;;
  *) echo "[start] OkHuman 可达: $OKHUMAN_URL (HTTP $_okh_code)" ;;
esac

# ── 声纹门控服务 (CAM++) ──
export VOICE_GATE_THRESHOLD="$(CFG_GET gate_threshold)"
VOICE_GATE_THRESHOLD="${VOICE_GATE_THRESHOLD:-0.60}"
if ! curl -s --max-time 2 "$GATE_URL/status" >/dev/null 2>&1; then
  echo "[start] 启动声纹门控 (CAM++ :$GATE_PORT, 阈值 $VOICE_GATE_THRESHOLD) ..."
  nohup "$PY" "$HERE/speaker/speaker_server.py" > /tmp/speaker_gate.log 2>&1 &
  for i in $(seq 1 90); do
    curl -s --max-time 2 "$GATE_URL/status" >/dev/null 2>&1 && break
    sleep 1
  done
  echo "[start] 声纹门控就绪 (pid $(pgrep -f "voice-chat/speaker/speaker_server.py" | head -1))"
else
  echo "[start] 声纹门控已在运行"
fi

# ── ASR：已拆成独立插件 asr/，这里只做探活 + 复用它的 start.sh ──
# 本插件可能被挪进日期层级目录，逐级向上找 <子树>/asr
ASR_DIR=""
_d="$HERE"
for _i in 1 2 3 4 5 6 7 8; do
  for _sub in "Frequently Used Plugins" "Rarely Used Plugins"; do
    _c="$_d/$_sub/asr"
    [ -d "$_c" ] && { ASR_DIR="$_c"; break 2; }
  done
  _d="$(dirname "$_d")"
done
[ -n "$ASR_DIR" ] || ASR_DIR="$HERE/../asr"
if curl -s --max-time 2 "$ASR_URL/v1/models" >/dev/null 2>&1; then
  echo "[start] ASR 已在运行 (由 asr 插件提供，端口 $ASR_PORT)"
elif [ -x "$ASR_DIR/start.sh" ]; then
  echo "[start] ASR 未运行，调用 asr 插件启动：$ASR_DIR/start.sh"
  "$ASR_DIR/start.sh" || echo "[start] ⚠ ASR 启动失败——语音识别会逐次报错重试"
else
  echo "[start] ⚠ 找不到 asr 插件（$ASR_DIR），且 :$ASR_PORT 无服务——ASR 不可用"
fi

# ── 控制台 WebUI ──
if curl -s --max-time 2 "http://127.0.0.1:$WEBUI_PORT/" >/dev/null 2>&1; then
  echo "[start] 控制台 WebUI 已在运行 (端口 $WEBUI_PORT)"
else
  nohup "$PY" "$HERE/webui.py" > /tmp/voice_chat_webui.log 2>&1 &
  sleep 1
  echo "[start] 控制台 WebUI 已启动 (http://127.0.0.1:$WEBUI_PORT/)"
fi

echo "[start] 启动 voice loop（首次 TTS 模型加载约 10s）"
exec "$PY" "$HERE/voice_loop.py"
