## 排查与清理（适用：空闲自查/怀疑有脱管等待进程时。2026-10-25 起排查，后续条目带各自日期）

```bash
# 找 PPID=1 的脱管 bash（我起的等待循环都长这样）
ps -eo pid,ppid,etime,cmd | awk '$2==1' | grep -E "^.*bash /tmp/okhuman-bash|while pgrep|while ! grep"
# etime 异常大（小时/天级）即可疑；确认它是不是自匹配：
tr '\0' ' ' < /proc/<pid>/cmdline; echo
cat /tmp/okhuman-bash-*.sh        # 看它在等什么，那个东西还在不在
kill <pid>                        # 确认是我自己起的等待循环才杀
```
杀前必查归属：**别碰**本机的常驻服务——OkHuman 实例本体、我依赖的 LLM 服务、调度/监控/桥类进程、插件二进制。这些在**这台**具体叫什么、端口归谁：先 `ss -ltn` 与 `ps -eo pid,ppid,cmd` 现查（本机已核对过的清单在 `host.md`，不进 git）。只杀 `/tmp/okhuman-bash-*.sh` 这类我自己的一次性循环。

## 待验证（不是结论，下次遇到再试）
- 10-17 那次 cut 失败的具体原因：`ffmpeg` 一次喂 **85 个 PNG 输入 + `hstack=85`** → `exit 8`。推测分批（8~12 张一批）能过，**未实测**，别当已验证路线用。

## 坑

- **`pgrep -f <模式>` 会匹配到发起它的 `bash -c` 自身**（模式串就在自己 argv 里）→ `while pgrep; do sleep; done` 死循环。
  模式写成带方括号的（`[r]ig.py`）或用 `pgrep -x`。
- **等一个后台任务只发一条等待**：超过 30s 的那条会转后台、完成时自动回包；同一轮里再叠第二条、第三条，
  就会收到一串迟到包（2026-11-25 一次渲染叠了 4 条，后面全是噪声）。要更长的等待就把那一条的预算写足。
- **`systemd-run` 不转发 stdin**（2026-11-24 实测）：`systemd-run … python - <<'PY'` 里的脚本进不去，python 收到空输入 → 静默跑完、退出码 0、日志空，看着像"跑过了"。后台跑脚本一律先写成文件，再 `systemd-run … /path/x.py`；核对时连日志文件是否存在一起看。
