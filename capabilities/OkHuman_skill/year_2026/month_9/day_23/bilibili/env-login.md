# 环境事实（所有子模块共用，先核对这些，别假设）


| 项 | 值 |
|---|---|
| 账号 | `config.json` 的 `account_name` / `account_mid`（账号由 agent 托管；登录核验对这两个值） |
| 登录态 | 两条来源：① browser 插件的持久画像（`--data-dir`，扫码一次跨重启存活）② **主人桌面浏览器画像的 sqlite**（§1 路线 B，2026-10-04 实测）。本机当前走哪条、画像落点见本机 `host.md` |
| 发帖方式 | **服务器端 Python requests 直连**（见 `dead-ends.md`「已验证死路」，页内 POST 走不通） |
| 发回复端点 | `POST https://api.bilibili.com/x/v2/reply/add`（**不需要 WBI 签名**，2026-10-28 实测 code:0；旧结论"必须签名"作废。签名只有 `arc/search` 需要，见 `dead-ends.md` §5） |
| 删除端点 | `POST https://api.bilibili.com/x/v2/reply/del`（实测 code:0） |
| 读评论端点 | `GET https://api.bilibili.com/x/v2/reply?type=1&oid=<AID>&pn=1&ps=20&sort=1` |
| oid 是什么 | 视频的 **aid**（数字），不是 bvid 也不是 cid |

## 1. 拿登录态（每次操作前做）

**先探现状再选路线**（本机当前走哪条、画像在哪见 `host.md`）：

```bash
find <本机仓库根> <家目录> -maxdepth 6 -name "cookies.sqlite" 2>/dev/null   # 有哪些桌面浏览器画像
# --data-dir 持久画像目录（browser 插件起过的那类）的落点见 host.md
```

- **路线 A（推荐，一次配好长期省事）**：起持久画像扫码一次，登录态跨重启存活：
  ```bash
  PROF=<画像目录绝对路径，落点见 host.md>; mkdir -p "$PROF"; chmod 700 "$PROF"   # 画像=凭据，放插件目录外
  (setsid <browserd：在 `browser` 条目，若本仓尚无该条目，按此描述在各台源语料里找> <端口> \
    --data-dir "$PROF" --idle 3600 </dev/null >/tmp/browser-<端口>.log 2>&1 &)
  ```
  → `browserctl <端口> open https://passport.bilibili.com/login` → `browserctl <端口> screenshot --out /tmp/bili-qr.png`
  → 内置 `view_image` 读出二维码给主人扫 → `browserctl <端口> cookies bilibili` 导出。
- **路线 B（无画像时的兜底，2026-10-04 实测 code:0）**：从**主人桌面浏览器的画像**只读取出 cookie（本机浏览器与画像根见 `host.md`；以下机制以 Firefox 为例）。
  主人桌面浏览器已登录 B 站（2026-10-04 实测），cookie 在 sqlite 里明文存（含 httpOnly 的 SESSDATA）：
  ```bash
  P=$(for d in <浏览器画像根>/*.default*; do [ -f "$d/cookies.sqlite" ] && echo "$d"; done)   # 画像名会变，且有的画像没有 cookies.sqlite（2026-11-20：zxhka8wa.default 无、zv0bthyg.default-release 有）→ 必须按「有 cookies.sqlite」筛，别拿第一个 *.default*
  cp $P/cookies.sqlite $P/cookies.sqlite-wal /tmp/               # -wal 必须一起拷，最新评论期 cookie 在 WAL 里
  ```
  ⚠️ 表名必须是 **`moz_cookies`**（查 `cookies` 表报 `no such table`，会被误判成"取不到/被加密"），
  且 **`-wal` 必须和 sqlite 一起拷**（只拷主库会缺表/缺最新 cookie）。这两条错一条就白判一次"此路不通"。
  ```python
  # 列名是 expiry（不是 expiration），host 取 '.bilibili.com'
  rows=c.execute("select name,value from moz_cookies where host='.bilibili.com' and name in "
                 "('SESSDATA','bili_jct','DedeUserID','sid','buvid3','buvid4','bili_ticket')").fetchall()
  open('/tmp/bili-cookie.txt','w').write('; '.join(f"{n}={v}" for n,v in rows))  # 随后 chmod 600
  ```
  验证 `GET /x/web-interface/nav` → `code:0` 且 `isLogin:true`，且账号与 `config.json` 的 `account_name`/`account_mid` 一致（2026-10-04 实测通过）。
  **用完必须删**：cookie 文件 **和** sqlite 副本（`/tmp/cookies.sqlite*` 改名过的也要删），
  `rm -f /tmp/bili-cookie.txt /tmp/ff-c.sqlite*`。别把 SESSDATA 打进日志/仓库/skill。

`document.cookie` 里**没有 SESSDATA**（httpOnly），走浏览器时必须用 CDP `Network.getAllCookies`——browser 工具已内置命令：

```bash
BP="<browser 条目根（browserd/browserctl 所在目录；若本仓尚无该条目，按此描述在各台源语料里找）>"
"$BP/browserctl" <端口> cookies bilibili        # 加 --json 出完整字段（domain/httpOnly/path）
```

返回 bilibili 域全部 cookie（含 SESSDATA 等 httpOnly）的 Cookie 头格式（`name=value; ...` 一行）；加 `--json` 出完整字段（domain/httpOnly/path）。

**完整登录流（还没有 SESSDATA 时；命令与 §1 路线 A 同一套 Go 二进制）**：

1. 起**持久画像**实例（登录态跨重启存活；默认临时画像一关就没）：
   ```bash
   BP="<browser 条目根（browserd/browserctl 所在目录；若本仓尚无该条目，按此描述在各台源语料里找）>"
   PROF=<画像目录绝对路径，落点见 host.md>; mkdir -p "$PROF"; chmod 700 "$PROF"
   (setsid "$BP/browserd" <端口> --data-dir "$PROF" --idle 3600 </dev/null >/tmp/browser-<端口>.log 2>&1 &)
   ```
2. `"$BP/browserctl" <端口> open https://passport.bilibili.com/login`
3. 截图二维码发给主人扫：`"$BP/browserctl" <端口> screenshot --out /tmp/bili-qr.png`，
   再用**内置工具 `view_image`**（`path=/tmp/bili-qr.png`）把二维码注入会话
4. 扫完验证 `GET /x/web-interface/nav` 为 `code:0 且 data.isLogin:true`，然后导出：
   `"$BP/browserctl" <端口> cookies bilibili`
5. 把含 `SESSDATA` + `bili_jct` 的 cookie 写进文件（`k1=v1; k2=v2` 格式，bash 直写纯 UTF-8），`chmod 600`。**SESSDATA 是账号令牌，别写进 skill 目录/仓库，放 /tmp 用完即弃。**

验证登录（每次操作前都做）：`GET https://api.bilibili.com/x/web-interface/nav`（带 cookie），`code:0 且 data.isLogin:true` 才继续。

> browser 插件的 `cookies`（CDP `Network.getAllCookies`）与 `browserd --data-dir <画像目录>` **在插件 README 里没有写**，
> 但都在代码里、可用（2026-10-28 实测）。别只读 README 就断定没有。
