# OkHuman 能力仓（功能层）

插件与技能的**功能层**唯一落点：代码/脚本 + 文档正文 + `meta.json`。本机绑定（`config.json`、`host.md`）不进这里，也不进 git——每台自己填。

- 规范：`RULE.md`（同一目录，随仓走）
- 校验：`tools/cap-check.sh`（功能层出现本机 token 就按 文件:行 报错）
- 加一条能力：建 `<分组>/<名字>/`，带 `meta.json` + 母文档；本机参数写 `config.json.example`，本机事实写到那台机器自己的 `host.md`。
- 移植一条能力：只拷功能层，然后在新机填 `config.json` / `host.md`。旧树不会被覆盖。
