## 接口（零依赖，只用标准库）

端口与绑定地址见本目录 `config.json`（键名以 `config.json.example` 为准，下文 `<port>` 即它）。

```bash
curl -s -X POST http://127.0.0.1:<port>/tts \
  -H 'Content-Type: application/json' \
  -d '{"text":"你好，English too","voice":"zf_xiaoyi","format":"json"}'
# -> {"path":"/tmp/tts_http_out/tts_xxxx.wav","seconds":1.23,"ms":456}

curl -s "http://127.0.0.1:<port>/tts?text=你好&format=wav" -o out.wav   # 直接拿音频字节
curl -s http://127.0.0.1:<port>/health                                   # {"ok":true,...}
```

合成加锁串行（Kokoro 非线程安全），并发请求排队即可。
