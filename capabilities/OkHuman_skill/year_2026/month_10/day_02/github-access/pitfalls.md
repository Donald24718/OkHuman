# 踩过的坑（症状骗人的排在前面）

0. **`~/.ssh/config` 里给默认 `github.com` 硬写 `ProxyCommand nc -X 5 -x 127.0.0.1:1080` 是陷阱**（2026-10-06 实锤）：隧道没起时**所有** git 操作报 `Connection closed by UNKNOWN port 65535` + `fatal: 无法读取远程仓库`，极易误判成"GitHub 不通 / 密钥失效"，而直连其实一直通。→ 拆成"直连别名 + 走代理别名"两个。
0b. **裸 TCP 读跳板机的 SSH banner 会返回空**，但 sshd 正常（完整握手与认证都通）→ 别据此判定服务器死了。
1. **chromium 不吃 `all_proxy`**：只设 `all_proxy=socks5://…` → `ERR_EMPTY_RESPONSE`。要让浏览器走代理，得给一个**本地 HTTP 代理**并设 `http_proxy=http://127.0.0.1:<port>`。
2. **自写 HTTP→SOCKS5 转发时，SOCKS5 握手后的 BND.ADDR+BND.PORT 必须整段吞掉**（ATYP=1→6 字节；ATYP=3→`len+2`；ATYP=4→18 字节）。少吞 2 字节 → 残留字节污染 TLS → 连接永久超时（症状：代理进程活着、SOCKS 直连正常，但经代理 000）。
3. **GitHub 登录页字段名会变**（2026-10-14：用户名 `#login_field`（`name=login`）、密码 `#password`、提交 `input[name=commit]`；页上有 `required_field_xxxx` honeypot 与一堆 `webauthn-*` hidden）。用旧选择器会出现"`#login` 不匹配但 `#password` 能匹配"，极易误判成"页面没加载全"。→ 每次先 `eval` 列一遍表单再填。
4. **往 React 受控 textarea 灌长正文**：`type` 对几千字符 + 反引号/中文不稳。正文先 `base64 -w0`，再在 `eval` 里解码 + native setter + `input` 事件（2026-10-14 实测 2204 字符一次成功）。
5. **网页操作发出来的评论作者是登录账号本人**，不是 agent 独立身份；要独立署名只能走 API+token。
6. **`GIT_SSH_COMMAND` 里嵌套引号会吞掉 `-o` 参数**（曾导致 `Host key verification failed`）→ 写进 `~/.ssh/config` 更可靠。
7. **浏览器插件的客户端必须串行调用**（2026-10-14 实锤）：两个客户端同时连同一个浏览器守护进程会互抢 CDP 会话，**全部**卡到超时并报"实例可能已退出"，而实例其实活着（`pgrep -a` 都在）。判据：先 `pgrep -a` 看有没有别的客户端在飞。另：长期不用的无头实例（实测跑过 1 天 15 小时后）会 CDP hang，处置是杀掉守护进程与浏览器进程后重起，或换个端口自己起。
8. **GitHub 已要求账号启用 2FA**（2026-11-13 起，否则限制账号操作）→ 登录流程可能被强制走验证，本条目的 curl 登录路线可能失效；遇到就先试网页/浏览器路线。
9. **`/tmp` 在重启后清空**：隧道、临时 cookie 都会没，`~/.ssh` 下的密钥与 config 不受影响 → 重启后第一步是重测可达性而不是怀疑密钥。
