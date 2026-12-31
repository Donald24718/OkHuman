# GitHub 访问与 push：先测直连，不通再走跳板机 SOCKS 隧道（母文档只做路由）

本条目不含机器值。别名名、跳板机地址、端口、私钥路径、仓库与账号一律在本目录 `config.json`（不进 git）与 `host.md`（不进 git）；键名以 `config.json.example` 为准。

## 要做什么 → 读哪份
| 要做什么 | 文件 |
|---|---|
| 判断这台现在能不能直连 GitHub、要不要起隧道 | `reachability.md` |
| 每次操作的走法（测直连 → 起隧道 → 走隧道干活） | `push.md` |
| 第一次在新机配：SSH 别名、密钥、把公钥加进账号 | `setup.md` |
| 没有 API token 时在网页上发 PR 评论 / 关闭 PR | `web-pr.md` |
| 踩过的坑（含症状骗人的那些） | `pitfalls.md` |
| 起隧道（幂等，读 config） | `scripts/start-tunnel.sh` |

## 遇到什么现象 → 读哪份
| 现象 | 文件 |
|---|---|
| `Connection closed by UNKNOWN port 65535`、"无法读取远程仓库" | `pitfalls.md` 第 0 条（先怀疑别名，不是 GitHub） |
| 直连测出来不通 / clone、push 卡住超时 | `reachability.md`、`push.md` |
| 隧道起来了还是连不上、端口被占、重复起了一个 | `push.md`、`pitfalls.md` |
| 网页填不进去、点了没反应、选择器不匹配 | `web-pr.md`、`pitfalls.md` 第 5–6b 条 |
| 别名或密钥在新机上不存在 | `setup.md` |
| 这台现在哪个出口能用、跳板机叫什么 | `host.md`（不进 git） |

## host.md 字段契约（没有这份，本条目在这台是半死的）
1. **可达性现取表**：几个 GitHub 域名与端口的当前结果 + 观测日期（判直连还是走隧道全靠它）。
2. **别名与密钥实际值**：`~/.ssh/config` 里三个 Host 别名叫什么、私钥文件在哪、权限。
3. **跳板机**：地址/用户/认证方式、它的接入与失效条件（欠费、`GatewayPorts`、被复用做 relay）。
4. **账号与仓库**：GitHub 登录名、公钥标题、开源仓 remote 用 SSH 还是 HTTPS。
5. **对端**：另一台的差异（原 `peer.md` 的内容归这里）；核对方法在 `reachability.md` 末节。
