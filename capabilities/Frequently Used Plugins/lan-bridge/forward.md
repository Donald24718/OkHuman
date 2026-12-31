# lan-bridge — 鉴权、转发边界、切实例、Origin、测试

## 鉴权
- `/login` 收表单或 query 的 `t`；成功发 `HttpOnly` cookie（`SameSite=Lax`，30 天）并 302 到 `/`。
- 机器侧请求用 `Authorization: Bearer <token>`。
- token 由桥自己生成：config 里留空即首启自动生成 32 位 hex 写回 `config.json`（权限 600），配置见 `run.md`。

## 转发边界
- 上游地址永远来自配置，绝不从请求里取——这条不是"白名单"，是"不变成开放代理"的边界。
- 端点/方法白名单于 2026-12-25 取消：桥只有一把 token，同一个 token 就是同一个权限，白名单不做身份分级，只把"没列到"变成 403——`/state`、`/prompts/file`、`/hard-truncate` 各漏过一次，且主程序每加一个端点这里就得同步加一次。剩下的边界只有两条：鉴权（不过 → 302 /login）、多上游桥必须点名实例（漏 → 400，见下）。路径存不存在、方法对不对，由上游判。
- 多上游未点名 = 400：漏写或写错都会静默打到默认实例，而错的形态是"回信来自另一个 agent"——不报错、看不见，所以必须响。只留两种回落：① 桥只挂一个上游（没得选）；② 页面壳（`/`、favicon 等）——人先落地看默认那个，同时把选择钉进 cookie，页面自己的 `/status`、`/events` 才接得上；换实例走 `/pick`。
- 桥自己的端点：`/login`、`/pick`、`/healthz`（免鉴权，给 okmon/排障用），其余全部转发给上游。

## 实例令牌（按端口现取）
- 上游实例自己带鉴权（2026-12-24 起）：转发前桥把带来的头换成**上游实例**的令牌。
- 取法：实例把生效令牌写在它数据目录的 `auth-token`（0600），数据目录按端口命名 `okhuman-<端口>`，所以从 `instances[].url` 的端口就能取（数据目录根：`OKHUMAN_DATA_ROOT` 环境变量优先，其次 config 的 `data_root`；两处都没设就不猜）。桥不再需要配第二份，换令牌也不失步。
- 取不到就删掉这个头（旧实例不鉴权；留着桥的 token 反而会被上游当成错凭据）。
- 401 时日志点名试过的文件路径（没设根时点名"没设"）。

## Origin 改写
- 主程序的写请求守卫要求 Origin 的 host 是本机地址（挡 DNS rebinding / 跨站页面）。
- 浏览器发给桥的是 `http://<局域网IP>:<桥端口>`，原样转过去会被判"不是本机同源"，所以桥把 `Origin`/`Host` 改写为上游自己的 origin（`http://127.0.0.1:<上游端口>`）。
- 威胁模型没被削弱：恶意跨站页面连桥都进不来（鉴权 cookie 是 `SameSite=Lax`，跨站 POST 不会带上）。
- 不带 Origin 的客户端（curl/脚本）不凭空加 Origin。

## 切实例
- 浏览器在 `/pick?inst=<id>` 选一次，钉进 `okh_inst` cookie（365 天），之后页面数据请求接得上。
- ❌ 不能靠 query 切实例：登录之后 `?inst=` 不读（2026-11-16 踩过）——机器请求把实例 id 放进 `okh_inst` cookie。
- 认不出的 `okh_inst` → 400，不静默落默认（2026-11-11 起）。
- `default_instance` 只用于 `/pick` 页面高亮与单上游桥。

## SSE
- `text/event-stream` 响应逐块 flush + `X-Accel-Buffering: no`，否则手机上流式输出变"最后一次性出来"。
- 转发 client 不设 Timeout（超时会把常驻 `/events` 流掐掉）；手机断开只断这条连接，上游 run 不受影响。

## 测试
`go vet ./...`、`go test ./...`（不需要网络、不需要配置；地址用 RFC 5737 文档保留地址，不指本机任何服务）：
- 未鉴权 302；空 token 401；cookie / Bearer 两种鉴权
- 多上游未点名 400；认不出的 inst 400；单上游不必点名
- webui 真正发的每个端点都到上游（登录 + 选过一次实例后，GET/POST 全过）
- SSE 逐块 flush（首帧 <300ms）；上游不可达 502；`/healthz` 免鉴权
- 按端口取上游令牌 / 取不到删头 / 没 Origin 不伪造
- token 留空时生成并写回 config.json、权限 600、重启后稳定
