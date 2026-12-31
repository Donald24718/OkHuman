# 跨机状态入口：`remctl.sh`

别再现场拼 `pgrep`/`systemctl`/`ss`/`nvidia-smi`——拼错一次付一小时。**主机只用 ssh 别名**：写 IP 会绕开别名里的密钥，认证失败会被误当成网络故障（2026-11-06 犯过一次）。

| 命令 | 干什么 | 要点 |
|---|---|---|
| `remctl.sh matrix [hosts]` | 每台：运行中的单元（标 `[user]`/`[system]`，决定用哪种 systemctl）+ 端口探活 + 每张卡显存归属哪个单元 + 自己起的脱管进程 | 显存归属按 `/proc/<pid>/cgroup` 判——这是"重启 user 单元会连带杀掉 agent 起的进程"的现场证据 |
| `remctl.sh owns <端口或名字> [hosts]` | 谁提供这个端口、进程属主、归属单元、**正确停法** | 数字端口从 `ss -tlnp` 取 pid（别用裸数字 pgrep，会撞无关进程）；非 root 看不到属主 → 自动走 `sudo -S -k`（口令从 `credential_file` 取，不回显） |
| `remctl.sh kill <host> <模式>` | 匹配 → 杀 → **再匹配复核**，没干净就非零退出 | 自动排除自己（按命令行认，别按名字）；没复核就起下一批会双倍跑 |
| `remctl.sh pre <host> [远端路径…]` | 跑远程命令前预检：免密、sudo 能力、远端文件在不在、非 ASCII 路径提醒 | 非 ASCII → 走 tar-over-ssh（见 `copy-redeploy.md`） |

## 机器名册来自 `config.json`（不在 git）

要填的都是同一类东西：看哪些主机别名、按什么模式认自家进程、每台探哪些端口、哪些台有卡、口令表在哪个文件、取其中哪一行。**清单以 `config.json.example` 为准，这里不逐个列举**——列举会随键的增减过期（2026-12-26 就发生过一次：加了 `credential_row`，这段没跟上）。
**没有 `config.json` 就报错退出（4）**——不静默用一组默认主机名/端口，否则等于把某台的名册当通用层。

## 判据落在脚本之外

- 单元的**属主**（user 还是 system）决定用不用 sudo，两棵树可能不同，且会随迁移动过；不要按记忆，`matrix`/`owns` 会标 `[user]`/`[system]`。
- 手工 `setsid nohup …` 起的实例会和单元抢端口：冒烟前先 `systemctl --user stop <那个实例的单元>` 再手动起。
- 非登录 ssh 里没有 bus：远端要管 user 单元，先 `export XDG_RUNTIME_DIR=/run/user/$(id -u); export DBUS_SESSION_BUS_ADDRESS=unix:path=$XDG_RUNTIME_DIR/bus`，否则会报 `XDG_RUNTIME_DIR not found`。
