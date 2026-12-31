# asr — 起停、配置、与 voice-chat 的关系

## 启动 / 停止

```bash
./start.sh        # 起 llama-server（端口见 config.json），探活到 HTTP 200 才返回
./stop.sh         # 停（pkill 模式限定 Qwen3-ASR，不误伤别的 llama-server）
```

## 配置（config.json）

键清单与必填说明以 `config.json.example` 为准：端口/绑定地址/模型与 mmproj 路径（相对本目录）/CPU 线程数/上下文长度/请求里 `model` 字段的取值。缺文件或缺键时 `start.sh` / `transcribe.sh` 报错退出（退出 4），不静默默认。

## bin/ 与 models/ 不进 git

根 .gitignore 排除 `bin/` 与 `models/`。取法：`bin` 是 llama.cpp 上游（github.com/ggml-org/llama.cpp）的 **CPU build**，只需要 `llama-server` 与依赖的 `.so`；`models` 是 Qwen3-ASR-0.6B 的 GGUF（上游 QwenLM/Qwen3-ASR）与配套 mmproj。本机的实际落点、大小与现状见本目录 `host.md`。

## 与 voice-chat 的关系

voice-chat 不再自带 ASR：它的 `start.sh` 探活 ASR 服务（端口在各自 config.json），不通就调用本插件 `start.sh`。本插件挂了 voice-chat 的识别会报错重试；voice-chat 挂了不影响本插件。
