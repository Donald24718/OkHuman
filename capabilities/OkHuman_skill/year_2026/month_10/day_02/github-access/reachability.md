# 先测直连，别先起隧道

顺序是硬的：**测直连 → 通则到此为止 → 不通才起隧道**。反过来做会把"隧道没起"变成所有 git 操作的报错（见 `pitfalls.md` 第 0 条）。

```bash
curl -s -m 8 -o /dev/null -w "%{http_code}\n" "$PROBE_DIRECT"   # 200 = 直连可用（值见 config.json）
timeout 20 ssh -T "$GIT_ALIAS_DIRECT"                             # 出现 Hi <用户>! = SSH 直连可用（别名见 host.md）
```

判据要点：
- HTTP 码与耗时是判据，**页面观感不是**。机器 load 高时 React 重页面会超时，同时刻这条 curl 才算数（2026-10-14 实测）。
- `github.com:22` 通不代表 `ssh.github.com:443` 不需要；后者是备用路径，写法见 `setup.md`（2026-10-06 实测两者都可连）。
- 主站曾在 IP 层被干扰过（2026-10-02 全 000，非 DNS 污染），**这是会复发的状态，不是永久事实**——所以每台每次都要现测，别照抄上一次的结论。
- 未认证 Search API 限 10 次/分钟且**按出口 IP 计**（共享 NAT 时第一发就可能 `API rate limit exceeded`）→ 每条间隔 ≥5s，或整批改走隧道换出口；core API 的 60/小时 是另一本账。

## 核对对端（换机或对照另一台时）
可达性、别名、跳板机地址**一律现取**，不要把另一台的别名/地址抄进正文：同一份 `~/.ssh/config` 在两台上的别名不同，照抄会得到 `Could not resolve hostname`（2026-12-26 实机对照）。各台的现值记在**那台自己的** `host.md`。
