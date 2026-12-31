# 新机一次性配三样：别名、密钥、把公钥加进账号

**1. `~/.ssh/config` 要三个 Host 别名**（名字在各台 `host.md` / `config.json` 里，正文不写死）：

| 别名用途 | 要点 |
|---|---|
| 直连 git 用 | `HostName github.com`、`User git`、指定 `IdentityFile`、`IdentitiesOnly yes`、**`ProxyCommand none`**、`StrictHostKeyChecking accept-new` |
| 走隧道的 git 用 | 同上，但 `ProxyCommand nc -X 5 -x 127.0.0.1:<SOCKS_PORT> %h %p` |
| 跳板机 / 隧道本体 | 跳板机地址与用户见本机 `host.md`；`ServerAliveInterval 30`、`ExitOnForwardFailure yes` |

**SSH-over-443 备用路径**：`HostName` 必须写 `ssh.github.com`，`git@github.com` 配 `-p 443` 不通（实测）。

**2. 本机生成一对密钥**（ed25519，comment 写清是哪台哪个 agent），私钥 0600，**不要复制进语料**——语料根会被同步/镜像，有外流面。

**3. 把公钥加进 GitHub 账号**：没有 API token 时走网页表单，实测一次成功的是传统 form
`POST /settings/ssh`，字段 `ssh_key[title]` / `ssh_key[key]`（不是 `/settings/keys`，正则别写错）。
**别走 PAT 路线**：新版 `/settings/tokens/new` 是 React，curl 抓不到 scope 字段，浏览器填受控组件也不稳（2026-10-06 实测）。

**4. 开源仓 remote 用 SSH，不要用 HTTPS**：GitHub 已不支持密码 push（`Password authentication is not supported for Git operations`）。

改 `~/.ssh/config` 前先备份（同名 `.bak-<日期>`），改完 `ssh -G <别名>` 核一遍解析结果。
