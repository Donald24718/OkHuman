# 每次操作的走法

```bash
# 1) 先测直连（判据见 reachability.md）
# 2) 直连不通 → 起隧道（幂等：已在听就什么都不做）
bash scripts/start-tunnel.sh
# 3) 走隧道干活（别名取法见 setup.md；下面的占位符都在 config.json.example 里有同名键）
git clone ssh://git@${GIT_ALIAS_VIA_PROXY}/<owner>/<repo>.git
git -C <仓> push ssh://git@${GIT_ALIAS_VIA_PROXY}/<owner>/<repo>.git main
curl -s -m 15 --socks5-hostname 127.0.0.1:${SOCKS_PORT} -o /dev/null -w "%{http_code}\n" https://github.com
export ALL_PROXY=socks5h://127.0.0.1:${SOCKS_PORT}        # 给非 git 的 HTTP 客户端
```

- 走隧道成功的判据：`git ls-remote` 能返回 SHA；经 SOCKS5 的探测返回 200（2026-10-06 实测 1.1s）。
- **判跳板机死活用三连**，别只凭一次失败下结论：`ping -c3 <跳板机>` → `timeout 10 bash -c '</dev/tcp/<跳板机>/22'` → `ssh -o BatchMode=yes <跳板机别名> 'echo OK'`。三连都断才怀疑欠费/关机，报主人，不要自己拿密码重试。
- 要密码时别写进命令行（会进进程列表与历史）：`sshpass -f <临时600文件>`，用完 `shred -u`；探测认证方式用 `ssh -o BatchMode=yes`，它不会挂在密码提示上。
