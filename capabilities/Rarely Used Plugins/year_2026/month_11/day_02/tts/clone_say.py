#!/usr/bin/env python
# IndexTTS-2.5 零样本音色克隆。默认参考音频 = voices/小k.wav，默认中文。
# 用法: <index-tts 自带 venv>/bin/python clone_say.py "要说的话" [输出.wav] [--ref 石荻] [--lang zh] [--device cpu|cuda:0] [--rate 1.15]
# 坑与实测数见 references/index-tts.md（必须 import infer_v2_5；首句别用短促短语开头）。
# index-tts 仓库根：环境变量 INDEXTTS_ROOT 覆盖；否则读本目录 config.json 的 indextts_root
# （键名以 config.json.example 为准）；两处都没有时明确报错退出 4，不静默默认路径。
import argparse, json, os, sys

HERE = os.path.dirname(os.path.abspath(__file__))


def _cfg_key(key):
    p = os.path.join(HERE, "config.json")
    try:
        with open(p, encoding="utf-8") as f:
            return json.load(f).get(key)
    except (FileNotFoundError, json.JSONDecodeError):
        return None


ROOT = os.environ.get("INDEXTTS_ROOT") or _cfg_key("indextts_root")
if not ROOT or not os.path.isdir(ROOT):
    sys.exit("clone_say: 找不到 index-tts 仓库根——设环境变量 INDEXTTS_ROOT，"
             "或在 %s 写 indextts_root（键名见同目录 config.json.example）" % os.path.join(HERE, "config.json"))

ap = argparse.ArgumentParser()
ap.add_argument("text")
ap.add_argument("out", nargs="?", default=os.path.join(os.environ.get("OKHUMAN_DATA_DIR", "/tmp"), "clone-out.wav"))
ap.add_argument("--ref", default="小k", help="voices/ 下的音色名，或音频文件路径")
ap.add_argument("--lang", default="zh")
ap.add_argument("--device", default="cpu", help="cpu 或 cuda:N（显存要 6.5 GiB 起，见 trouble/gpu-window）")
ap.add_argument("--rate", type=float, default=1.0, help="duration_factor：整体语速，>1 慢、<1 快（库内 0.5~2.0）；虚词被吞、字级分段配不开时用它放慢")
a = ap.parse_args()

ref = a.ref if os.sep in a.ref else os.path.join(HERE, "voices", a.ref + ".wav")
if not os.path.exists(ref):
    sys.exit("参考音频不存在：%s（放进 %s/voices/ 或用绝对路径）" % (ref, HERE))
if not os.path.isabs(a.out): a.out = os.path.abspath(a.out)

sys.path.insert(0, ROOT)
os.chdir(ROOT)                      # config.yaml / checkpoints 是相对路径
from indextts.infer_v2_5 import IndexTTS2
tts = IndexTTS2(cfg_path="checkpoints/config.yaml", model_dir="checkpoints",
                use_bf16=False, device=a.device)
tts.infer(spk_audio_prompt=ref, text=a.text, output_path=a.out, lang=a.lang, duration_factor=a.rate)
