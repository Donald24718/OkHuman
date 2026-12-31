## 启动 / 停止

```bash
./start.sh      # 声纹门控 + 复用 asr 插件起 ASR + voice_loop（内部拉起 tts 插件的 serve，首次模型加载约 10-30s）
./stop.sh       # 全部停止（模式已限定本插件路径，不误伤 OkHuman 的 LLM 服务）
```

**运行位置**：见本目录 `host.md`（各台生产语料树与影子副本的历史；新仓里启动以本条目目录为准）。

`start.sh` 幂等：门控已在跑就跳过；ASR 先看 `asr_url` 是否可达，不通则调用 `asr/start.sh`（找不到插件只警告不拦启动）；OkHuman 不可达时同样只警告。
（语音轮次会逐次报错重试，拉起来 OkHuman 即可恢复。）

## 配置（本目录 config.json；键名与必填项以 `config.json.example` 为准，本机值在 config.json，机器值细节见 host.md）

- 必需键：`okhuman_url` / `asr_url` / `gate_url` / `webui_port` / `data_root`——缺一即退出 4（voice_loop / start.sh / webui.py 各自检查）
- 功能参数（缺省可用）：`gate_threshold`、`mic`、`speaker`、`max_reply_chars`、`kokoro_voice`；`tts_dir` 可缺（缺省向上查找 tts 条目）
- 路由：`instances[]` 的机制见 `deps.md`（每个实例绑一个唤醒词；只配一个时唤醒门控自动关闭）

> 实例带鉴权（2026-12-25 起只认 Bearer）：这里的每一条出实例请求（`/enqueue` `/events` `/queue` `/status` `/history`）都带令牌，令牌按端口现取 `<data_root>/okhuman-<端口>/auth-token`（`okh_auth.py`；`data_root` 在 config.json，`OKHUMAN_DATA_ROOT` 可覆盖；讲规则不讲配置：实例**生效的**数据目录是 `<根>/okhuman-<端口>` 就成立，URL 要带显式端口）。取不到就不带头 = 旧实例（不鉴权）照旧。**不用配第二份、换令牌也不用重启语音侧。**`start.sh` 的就绪探测同样带它，并把"连不上"和"401（我这份令牌不对）"分开报——不然实例明明在跑会被说成不可达。测：`python3 test_okh_auth.py`。

追加你的声纹样本：`curl "<gate_url>/enroll?wav=/path/新录音.wav"`（门控运行中；样本存 `speaker/enrollments/`，已注册名册见 host.md）。
