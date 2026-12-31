适用：把任意一张家族图（立绘或代码头像）裁成聊天软件用的头像档位。档位是这套设计定下的：**512 / 256 / 128 / 64 / 40**（64px 是还能认出的下限，判据见 `code/SPEC.md`）。

```bash
python3 -c "
from PIL import Image
import sys
src, outdir = sys.argv[1], sys.argv[2]      # 输入见 host.md §2；输出落本机头像目录，别写 /tmp（重启即失）
im = Image.open(src).convert('RGB')
for s in (40,64,128,256,512):
    im.resize((s,s), Image.LANCZOS).save(f'{outdir}/avatar_{s}.png')
" <输入图> <输出目录>
```
代码头像那一路不用这里裁——各家脚本自己会一次出五档（见 `code/README.md`）。
