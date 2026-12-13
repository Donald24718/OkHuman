## 构建与测试

```bash
CGO_ENABLED=0 GOPROXY=off /usr/local/go/bin/go vet ./...
CGO_ENABLED=0 GOPROXY=off /usr/local/go/bin/go test -count=1 ./...   # 10 个测试：字段容错/坏meta可见/同名不吞/内联折叠/权重/kind/分词/资产目录带meta不剪/嵌套子skill不索引/公开仓skills判kind
```
纯标准库、无依赖、CGO 关。**不做交叉编译**（只 Linux）。

## 运维

- 本目录**随主仓一起提交**（本仓把插件收在 `plugins/` 下，不是各自独立仓）。要回到拆向量前用本仓 git 历史（上游那个回滚点号在本仓不存在，别去找）。
- 没有留旧的备份文件（`scout.bak-*`、`index.json.bak-*` 都不在目录里）——回到拆向量前用 git，别按文件名找。
- 起法：本仓不带 systemd 单元。手工起（进程读自己目录下的 `config.json`，`plugin_root` = `..`）：`(setsid plugins/scout/scout </dev/null >>/tmp/scout-logs/scout.log 2>&1 &)`。
- embed 后端（`:8591`）已不再需要，随本次改造停止。
