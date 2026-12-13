## API（:8480）

| 端点 | 说明 |
|---|---|
| `GET /search?q=&page=` | 顶层键 `q,total,page,page_size,model,results[],same_name`；`results[]` 每条 `name,keywords,summary,path,kind,score,breakdown{nameKw,kwKw,pathKw,sumKw,score}`。`page_size` 是**常量 10、不可传参**（传 `?page_size=3` 回显仍 10）；`page=` 可用，`total` 封顶 50 |
| `POST /doc` | body `{name,keywords,summary,path}` → manual 条目（内存，重启丢） |
| `DELETE /doc?name=` | 删同名条目 |
| `POST`/`GET /reindex` | 重扫；返回 `{indexed,new,changed,unchanged,removed,same_name,missing_keywords,meta_problems}` |
| `GET /doctor` | 当场重扫并与内存索引对照；顶层键 `ok,docs_index,docs_live,issues[],same_name(计数),missing_keywords(计数),same_name_groups[],meta_problems`。`issues[]` 每条 `{issue,name,path,fix}`，`issue` 只有 `stale_in_index` / `missing_from_index` / `no_keywords`（后一类的计数在顶层 `missing_keywords`）；**同名不在 `issues[]` 里**：走 `same_name_groups[]`，每条 `{issue:"same_name",name,paths,fix}`——字段是 **`paths`（数组）**不是 `path`；另有顶层 `same_name` 计数。**只报告，不改数据** |
| `GET /health` | `{ok,port,docs,same_name,missing_keywords,model:"off"}`（`model` 保留只为老调用方不报错） |

启动即扫树建索引（无 CLI 子命令；`./scout reindex` 已删）。
