## 语料与字段

语料 = `plugin_root` 下任意深度、含 `meta.json` 且 `summary` 非空的目录。本仓的 `plugin_root` = `..`（= `plugins/`）：
插件在 `plugins/<名字>/`，技能在 `plugins/skills/<名字>/`。但**已索引的目录不再向下走**：母文档目录下再嵌一个带
`meta.json` 的子技能只索引母，子的那个不单独成条（2026-11-07 `TestNestedSubSkillNotIndexed`）。条目四件套：

| 字段 | 来源 |
|---|---|
| `name` | `meta.json` 的 `name`，缺省用目录名 |
| `keywords` | `meta.json` 的 `keywords`（**字符串或字符串数组都接受**）；若 summary 里内联写了「关键词：…」，那截会被折进 keywords 并从 summary 摘掉（同一信号不算两遍） |
| `summary` | `meta.json` 的 `summary`（必填，空则跳过） |
| `path` | 目录路径 |
| `kind` | 路径里出现**独立目录段** `OkHuman_skill` 或 `skills`（本仓就是 `plugins/skills/`；上游另有叫 `OkHuman_skill/` 的布局）= `skill`，否则 `plugin`。判定带两侧分隔符，`my_skills/` 这种不算（`TestKindOf`、`TestKindOfPublicLayout`） |

另有 manual 条目（`POST /doc` 写入，`reindex` 不清除；**只在内存，重启会丢**）。
运行时资产目录（`venv`/`data`/`speaker`…）剪枝，但**目录自己带 meta.json 就不剪**（2026-10-16 `asr` 撞名教训）。

**同名不自动取舍**（2026-11-05，用户定）：两处同名就两条都返回 + `same_name` 计数，由 agent 看见后自己删。
旧代码用 `seen[name]` 去重，谁被看见取决于 WalkDir 顺序 —— 那是真 bug，已修。

## 打分

`score = 0.30*nameKw + 0.35*kwKw + 0.25*sumKw + 0.10*pathKw`
分词不变：中文 unigram+bigram、英文/数字整词、中英双向词桥（XLING）。
阈值 `score>0.02`，**每页 10 条（2026-11-05 用户定：一次给够，不翻页）**，上限 50；同分按 path 稳定排序。`page=` 仍可用（老调用方不破）。
