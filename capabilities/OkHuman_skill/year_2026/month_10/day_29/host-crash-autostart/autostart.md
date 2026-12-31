# 开机自启：为什么会在开机那一刻失败，怎么改

通用机理与命令形态在这里；**这台有哪些单元、挂了哪些盘、排序如何**见 `host.md`。

## 依赖链的第一环是数据盘挂载

桌面会话里由 udisks 自动挂的盘，挂载发生在**开机后几分钟**——而 unit 在开机后十几秒就尝试了。此时会看到两种失败码，成因不同但都先查挂载：

- `203/EXEC`：`ExecStart` 的路径不存在（盘没挂），**或**路径里有空格被切断（见下）。
- `200/CHDIR`：`WorkingDirectory` 在未挂载的盘上。**机理：systemd 先 chdir 到 `WorkingDirectory`，再跑 `ExecStartPre`** —— 所以"等盘挂好"的等待脚本根本没机会执行，它救不了这一层。

有 `Restart=on-failure` 时症状不是"起不来"，而是"**空转几分钟后自己好了**"——只看 `is-active` 会漏掉；`NRestarts` 是判据，**`Restart=no` 的单元失败一次就永久 failed**（`NRestarts=0` 不是"没重启过=正常"）。一次带时间戳的实测竞态只差 2–3 秒（2026-12-08 观测）：同一批里某个单元活了，只是因为它的尝试时刻刚好落在挂载之后——撞运气不是设计。

两层都要有，缺一不成立：

1. **fstab 静态挂载**。要点：显式写 `nosuid,nodev`（只写 `defaults` 会在下次开机把这两项去掉，静默改变挂载语义）；`nofail` = 缺盘/坏盘不卡开机；`passno=0` = 开机不 fsck。挂载点含非 ASCII 直接写 UTF-8——fstab 的转义只对空格/`\`/`#` 有效且是八进制，`\xNN` 会解析出错。挂载是并行的，多花的时间≈最慢那块盘的 spin-up，不是累加。改后三连：`findmnt --verify` → `sudo systemctl daemon-reload` → 列 mount 单元应全 active，且 `systemctl show <unit> -p FragmentPath --value` 指向 generator（= 由 fstab 接管，不再是 udisks 的 transient 单元）。**`daemon-reload` 不会卸载已挂载的盘**（adopt 而非重挂），所以能在运行中的会话里安全改 fstab。
2. **就绪门**：`ExecStartPre=<一个轮询脚本> -t <秒> <关键路径…>`。user 单元**用不了 `RequiresMountsFor=`**——`.mount` 单元属 system manager，user manager 看不见，跨 manager 无依赖，只能自己等。坑：`ExecStartPre` 计入 start timeout，默认值会掐掉长等待 → 同单元里显式 `TimeoutStartSec=`。含空格路径在单元文件里用引号包。
   两个正解要一起用才有效：① 加 `Restart=on-failure` + `RestartSec`；② **去掉单元的 `WorkingDirectory`，改由包装脚本第一行 `cd`**（这样等待脚本才真的先跑）。只做②，`ExecStart` 在没挂的盘上仍会一次即死。

## 其它会踩的

- **路径含空格 → `status=203/EXEC`**：单元文件里的 `ExecStart` 会被按空格切断，`verify` 报 `Command … is not executable`。两种解法：整条路径各加双引号（2026-11-19 实测可行），或指向无空格的包装脚本。注意与"路径不存在"那种 203/EXEC 区分。
- **`status=209/STDOUT`**：`StandardOutput=append:<路径>` 由 systemd 在 `ExecStartPre` **之前**打开 stdio——目录此刻不存在就连脚本里的 `mkdir` 都跑不到。目录要么此刻就在，要么在别处先建好。**改单元的 stdio 不影响在跑的进程**（它仍写启动时打开的 fd）：判真实落点看 `/proc/<pid>/fd/1`，别看磁盘上的单元文件。
- **同名 transient 会挡住持久单元**：`enable` 报 `is transient or generated`、`start` 报 `Unit not found`。顺序必须是 `stop <名>`（`--collect` 回收 transient）→ `daemon-reload` → `enable` → `start`。
- **重启一个 user 单元会连带杀掉同一 cgroup 里所有"非单元"进程**（实测 2026-11-05）：`setsid` 只脱离**进程组**，**不脱离 systemd 的 cgroup**。从实例里用 `setsid` 起的常驻服务仍挂在该实例的 cgroup 下，实例被 restart 就一起收走。反过来：**实例异常崩溃时 cgroup 还在**，那些服务变成孤儿**带着旧配置继续跑** →「配置改了行为没变」先按端口取 pid、看进程多老。要让某服务不被连坐，就给它自己的单元。
- `Linger=yes` 才能不等登录。
- 校验语法：`systemd-analyze --user verify <unit>`（无输出=通过）。`systemctl verify` 没有这个动词。
- drop-in 里放键要放对段：`StartLimitIntervalSec`/`StartLimitBurst` 属 `[Unit]`，写进 `[Service]` 会每次加载报 `Unknown key name … ignoring`。
- 接管一个手工起的常驻进程前先确认没有旧进程（列该前缀的所有单元 + `pgrep`），否则会双起（桥类进程双起会抢登录）。
- 临时实例（跑一次就撤）用 `systemd-run --user --unit=<名> --collect …`，它自己处理转义，路径含空格也没问题——"不能含空格"只针对写死的单元文件。

## 开机后确认（跨机同一套）

列该前缀的单元 `is-active` → 按端口 `ss -ltn` 核 → 看某个单元的近期日志 → `journalctl -b --user | grep -E '203/EXEC|200/CHDIR'` 应为空 → mount 单元的 `Active since` 应贴近开机时刻（`uptime -s` 对时间）。**改完 fstab 不能靠重启自证**（会杀掉自己），只能等下次开机按上面几条判。
