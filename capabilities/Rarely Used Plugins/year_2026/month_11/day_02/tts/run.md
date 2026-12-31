## 启动 / 停止 / 用

服务端口见本目录 `config.json`（键名以 `config.json.example` 为准）。

```bash
./start.sh                       # 起常驻 HTTP 服务（模型后台加载，就绪前 /health 返回 ok:false）
./say.sh "要念的文本" [输出.wav]  # 直接合成；服务没起会自动拉起；stdout 打印 wav 路径
./stop.sh
```

缺 `config.json` 时：`start.sh` / `say.sh` / `server.py` / `clone_say.py` 都明确报错退出 4，不静默默认。
