# 把网页 / 图形场景跑在另一台的显示器上

适用：想让一台**没有桌面的机器**驱动另一台接了显示器的机器出画面（做视觉/图形实验时比在本机开浏览器干净）。下面全是 2026-12-20 在一台集显机器上做的实测；那台的硬件、浏览器版本、当前部署位置在 `host.md`。这与浏览器插件（本仓 `browser` 条目）是两回事：这里操作的是对面的桌面。

- **传场景**：`tar cf - <目录> | ssh <对端> 'mkdir -p ~/okhuman/<名> && tar xf - -C ~/okhuman/<名>'`（几百 KB 不到两秒；非 ASCII 路径同理走 tar-over-ssh）。
- **静态服务必须绑 `0.0.0.0`**：只绑回环时别的机器打不开。服务脚本里把日志走 stdout 并覆盖 `log_message`，否则 `StandardOutput=append:<文件>` 收不到访问记录（默认走 stderr，只进 journal）。
- **ssh 里起 transient 单元先设 bus**：`export XDG_RUNTIME_DIR=/run/user/$(id -u) DBUS_SESSION_BUS_ADDRESS=unix:path=$XDG_RUNTIME_DIR/bus`，否则 `Failed to connect to bus`。给图形程序传 `DISPLAY` 用 `--property=Environment=...`。
- **headless 浏览器默认没有 WebGL**：探针回"无 WebGL2"、页面报 `Error creating WebGL context`、截图只有一张几 KB 的全黑图——**全黑的截图不是"页面坏了"，是 GL 没起**。加 `--enable-unsafe-swiftshader` 才有画面（软件 GL，慢但正确）。
- **开真实窗口必须 `--no-sandbox`**：否则 `Network service crashed` 且一个请求都不发（当时差点判成页面坏了）。
- **已有浏览器实例时 `--new-window` 只是发 IPC 就退出**：窗口归那个老实例（它可能挂在别的单元下），transient 单元里等不到它。要可控生命周期就另起进程并自己管。
- **对面没有截图工具时，别传图，让页面自己上报**：场景加一个 `?report=1`，每秒 `GET /__report?fps=&calls=&probe=…` 进服务日志——数值比看图好判，也不用来回传文件。
