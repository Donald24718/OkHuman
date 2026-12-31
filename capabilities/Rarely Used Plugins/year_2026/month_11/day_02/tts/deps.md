## Python 依赖（venv/；版本与取法见 host.md）

安装清单以**代码 import 面**（`engine.py` / `serve.py`）为准：`kokoro`（引擎加载时懒 import `KPipeline`）、`phonemizer-fork`、`cn2an`、`jieba`、`misaki`、`soundfile`（torch 随 kokoro 带）。

坑（2026-12-27，主审真跑照出）：`misaki` 自身依赖声明不完整——只装它 `import misaki` 会失败，需另装 `ordered_set` 与 `pypinyin`。

venv 建好后必须把 import 面跑一遍（判据）：
`venv/bin/python -c "from kokoro import KPipeline; import phonemizer, cn2an, jieba, misaki, soundfile, torch"`
