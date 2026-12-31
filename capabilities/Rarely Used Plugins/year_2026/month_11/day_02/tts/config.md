## 配置（config.json）

机器值（HTTP 端口/地址、默认音色、输出目录、index-tts 仓库根）一律从本目录 `config.json` 读，代码里不写死；
必填键清单与占位说明以同目录 `config.json.example` 为准，正文不重述第二遍。
缺文件或缺键时，条目代码一律明确报错退出 4。
