# 没有 API token 时：在网页上发 PR 评论 / 关闭 PR

前提：用浏览器插件（若本仓尚无该条目，按此描述在各台源语料里找），且**必须串行**（见 `pitfalls.md` 第 7 条）。多 agent 共用一个浏览器实例时按自己的 id 隔离标签页；端口与实例名见本机 `host.md`。

```bash
CTL open https://github.com/login
CTL type "#login_field" "<用户名>" --clear
CTL type "#password"    "<密码>"    --clear     # 口令从凭据条目取（本条目不存），别手打进历史
CTL click "input[name=commit]"                  # 成功 = 跳转回 github.com 根路径
CTL open  https://github.com/<owner>/<repo>/pull/<n>
CTL wait  "textarea#new_comment_field" 20000
# 长正文：base64 → eval 里解码 + native setter + input 事件（写法见 pitfalls.md 第 4 条）
CTL click "text:Close with comment"             # 留言+关闭一步；纯留言点 "Comment"
```

- PR 页上通常有两个提交按钮（`Close with comment` 与 `Comment`）：先用 `eval` 列 `button[type=submit]` 的文本与可见性再点，别瞎点。
- 单写一行 `/close` 也能关（GitHub special comment），但点 `Close with comment` 更可靠，`/close` 只当双保险。
- **事后用公开 API 复核**，别只信页面观感：`GET /repos/<owner>/<repo>/pulls/<n>` 看 `state`/`closed_at`，`.../issues/<n>/comments` 看最后一条的作者与长度。
