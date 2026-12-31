## 两种协议，别搞混

- **`server.py`（HTTP，端口在 config.json）**：给外部调用方用，本插件 `say.sh` 走这条。
- **`serve.py`（stdin 一行文本 → outdir 出 wav）**：**voice-chat 仍在用这条**（若本仓尚无该条目，
  按此描述在各台源语料里找同名条目），就绪标记是日志里的 `[kokoro] Ready`。
  改协议要同时改 voice_loop 的 `KokoroTTSServer`。
  `serve.py` 的 outdir / voice 由调用方以环境变量 `KOKORO_OUTDIR` / `KOKORO_VOICE` 按次注入
  （voice-chat 就是这么用的），它自己不读 config.json。
- 两者共用 `engine.py`（模型加载 + 中英混读 G2P），只有一份实现。
