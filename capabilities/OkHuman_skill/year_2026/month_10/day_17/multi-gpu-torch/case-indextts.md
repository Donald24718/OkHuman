# 实测案例：IndexTTS-2.5 零样本音色克隆放多卡上（2026-10-17 首测，2026-10-25 复测）

完整跑法、接口、耗时与输出规格在 `tts` 那条能力里（若本仓尚无该条目，按此描述在各台源语料里找：路径含 `…/tts/references/index-tts.md`）。这里只留**多卡视角**的结论，别在两处重复维护。

## 怎么放卡
```bash
cd <该项目的目录>            # 实际路径见 host.md / 那条 tts 能力
CUDA_VISIBLE_DEVICES=GPU-…   # host.md 卡表里挑一张空卡的 UUID
  .venv/bin/python 脚本.py   # 进程里就是 cuda:0
```
用完停进程；哪张卡是留给谁用的见 `host.md`。

## 多卡视角的结论
- fp32 权重常驻 6.5 GiB（`use_qwen_emo=True` 时 8.2 GiB）→ 16GB 级卡绰绰有余；加载 21–27 秒（V100-16GB 实测）。
- 9~14 字句 4~5 秒、28~44 字句 8~12 秒（同机器、fp32）。
- **CPU 模式一定能跑**（`device="cpu"`，2026-10-25 实测慢约 4 倍）→ 卡都被占时的保底，别硬等空卡。
- **精度开关的坑（这条最容易被抄错）**：2.5 的类（`indextts.infer_v2_5`）**只有 `use_bf16`，没有 fp16 路径** → sm_70 上只能 `use_bf16=False` 走 fp32。而 2.0 的类（`indextts.infer_v2`）参数名是 `use_fp16`，**两个类同名 `IndexTTS2`**——别照抄参数名，也别信框架自己报的 bf16 支持（`rules.md` 铁律四）。
