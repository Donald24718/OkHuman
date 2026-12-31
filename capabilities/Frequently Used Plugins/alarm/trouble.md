# alarm 排障

| 现象 | 真因 | 处理 |
|---|---|---|
| 日志有 fired 但没声音 | 用户会话无音频输出 / ffplay 起不来 | 手动 `ffplay -nodisp sounds/default.wav` 验证；检查音频设备 |
| TTS 铃声没念出来，回退默认音 | `tts_url` 指向的 TTS 服务没跑 | 起 TTS 服务；或 config 里 `"tts_url":"off"` 免回退报错 |
| 该响没响 | 到点机器关机且超过 miss_window_min | `data/fired.log` 有 missed 行；once 闹钟 status=missed |
| 端口占用起不来 | `listen` 的端口被占 | 改 config `listen` 后重启 |
| 重启后闹钟还在 | 正常 | 状态在 `data/alarms.json`，进程重启不丢 |
