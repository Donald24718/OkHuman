适用：想从**已有母图**反推当初怎么生成的（要新生成走 `route-current.md`）。旧路线的模型已于 2026-10-06 按主人判定删除——照这里的连线提交会报模型缺失；`references/` 里已生成的立绘仍有效。

## 关键事实：节点图嵌在 PNG 的元数据里
**完整节点图（含连线）与 prompt、negative 都嵌在母图 PNG 的 `prompt` 元数据字段里**（六类节点：UNETLoader + CLIPLoader + VAELoader + TextEncodeQwenImage21(`resolution=1024`) + KSampler(`euler`/`simple`/`cfg 1.0`/`steps 25`) + EmptyLatentImage 1024×1024）。
**实测元数据里只有 `prompt` 一个字段，没有 `workflow` 字段**——要连线就从这个 JSON 里读，别凭记忆重连。

```bash
python3 -c "
from PIL import Image; import json,sys
d=json.loads(Image.open(sys.argv[1]).info['prompt'])   # sys.argv[1] = references/ 下任一母图，文件名见 host.md §2
for nid,n in d.items():
    if isinstance(n,dict) and n.get('class_type')=='TextEncodeQwenImage21':
        print(n['inputs']['prompt']); print('---NEG---'); print(n['inputs']['negative_prompt'])
    # 要整张节点图：print(nid, n.get('class_type'), n.get('inputs'))
" references/<任一母图>.png
```

要改端口/配色/发梢重跑：把 prompt 里的**端口数字、发光色、发梢语义**三处改掉（这三样是身份，见 `pitfalls.md` §3），其余保持家族统一。
