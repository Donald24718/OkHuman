# 取用方式：只取字段，绝不打印整份

## 取一条里的一个字段（我的命令里只出现文件路径，不出现口令本身）
```bash
gpg --batch -q --decrypt --pinentry-mode loopback \
    --passphrase-file ~/.secrets/vault.key ~/.secrets/vault.gpg 2>/dev/null \
  | awk '/^github /{for(i=1;i<=NF;i++) if($i ~ /^pw=/){print substr($i,4); exit}}'
```
更稳的做法是把管道直接接给目标程序（`git` / `curl` 的参数），连回显都不要。
2026-10-03 实测：只回显目标那条的字段；口令不出现在命令文本里，因此不进会话记录的命令行。

## 口令在 `host.md` 的清单表里时（不在 vault）
按表取列，同样不让口令进命令文本：
```bash
PW=$(awk -F'|' '/<地址特征>/{gsub(/[ `]/,"",$5); print $5}' "$PWD/host.md")
SSHPASS="$PW" sshpass -e ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
    -o ConnectTimeout=8 -o PreferredAuthentications=password -o PubkeyAuthentication=no \
    <用户>@<对端地址> '<命令>'
```
- 表里某行写「同上」= 取它上一行的口令列（实测：只有取上一行才通过）。不要猜、不要在回复里回显。
- 需要提权：`echo '<口令>' | sudo -S <命令>`，且不回显。
- `<对端地址>`/`<用户>`/`<地址特征>` 这些机器值只在本目录 `host.md`；本文件不存具体地址、端口、别名。

## 核对对端（换机或对照另一台时）
1. 先 `ss -ltnp` 看端口在谁手里，再决定用哪个实例——别照旧文档里的目录名、单元名去找（旧文档会过期，实例会换端口）。
2. 对端的实例目录、数据目录、单元名、卡表**不要抄在这里**：那是那台自己的 `host.md` 该记的。若本仓里已有条目 `host-crash-autostart`，两机对照看它；没有就以各台自己的 `host.md` 为准。
3. 扫"凭据有没有漏进会话存档"就按实例数据目录下的 `session-records/`、`session-summaries/` 扫；实际路径见 `host.md`。
