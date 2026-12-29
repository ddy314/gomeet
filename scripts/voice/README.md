# 个人语音增强实验

客户端已经包含 [训练权重](../../internal/voice/mask.bin)，正常使用只需在 GoMeet 里录入声音特征。Python、训练集与 CUDA 仅用于开发实验。

## 处理方法

- 录入时对每个频带的幅度做时间平均，再按全频带的平均幅度归一化并取对数。保留 64 个数，丢弃相位、时序和原音。麦克风、位置、房间都会影响这些特征。
- 每 10 ms 更新一次 20 ms 正弦窗的 1024 点频谱。低频保留单个频点，高频分组合并。模型输入依次是当前的对数功率谱、相对于近期功率的变化、录入特征、近期频谱形状与录入特征之差。两种递推统计量分别跟踪功率和幅度。
- 三层全连接网络按 256 → 192 → 128 → 64 计算每个频带的目标幅度占比。训练时合成其他人说话、频响差异、背景底噪、窄带嗡声与瞬态干扰，额外惩罚独说时的失真和起音损失。网络共 82,304 个参数，使用 329,216 字节的 float32 权重。
- 重建时保留混合相位，使用平滑的频带增益和非零下限。根据近期目标能量占比在分离与轻微增益间过渡，减少独说时音色变化。7.5 kHz 以上使用相邻四个频带的平均增益。重叠相加带来 480 个采样点的延迟。原有的传统降噪可独立开关。
- GPU 路径把每个 20 ms 包已有的两组特征一次上传。两个工作组各处理一个时间步，三层共用一次内核调度，中间结果保存在工作组局部内存。权重按输出神经元连续排列。驱动初始化在后台进行，单次推理等候预算为 3 ms，超时后对当前输入重新用 CPU 推理。不会把迟到的结果用到下一帧。

## 评测

从 [LibriSpeech ASR Corpus](https://www.openslr.org/12/)（© 2014 Vassil Panayotov，[CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)）解码、重采样并提取频谱用于训练和测试。仓库提供自行训练的权重，不包含录音。按说话人目录名字典序使用 dev-clean 前 32 人每人前 125 秒训练，后 8 人用于开发验证。模型确定后使用独立的 test-clean 全部 40 人做以下评测。

每人取前 8 秒录入，第 11 至 19 秒作为目标。双人混音按说话人目录顺序环形相邻配对，40 对各自轮流作为目标，共 80 次。噪声测试加入白噪声与 119 Hz 嗡声。干扰与目标的均方根幅度相等。用客户端实际的麦克风滤波代码处理，补偿算法延迟后，比较与干净目标之间的平均 SI-SDR（dB，越高越好）。结果不含设备、编解码和网络。

| 场景 | 原有降噪 | 原有降噪 + 个人增强 | 超过原有降噪的次数 |
| --- | ---: | ---: | ---: |
| 双人混音 | 0.00 | 2.81 | 75 / 80 |
| 白噪声和嗡声 | 1.57 | 5.18 | 35 / 40 |
| 干净独说 | 33.90 | 23.67 | 4 / 40 |

双人混音中，换用干扰者的录入特征，目标 SI-SDR 均值降到 −4.24 dB。80 次比较中使用本人的特征都优于使用对方特征。该结果来自英文朗读和人工混音。说话人与录音设备、录音环境的差异可能同时起作用。实际中文会议、远场混响、多人同室以及与其他分离模型的对比还需要独立测试。干净独说的保真度下降，建议按环境开启。

Linux、i7-14650HX 与 RTX 4060 Laptop 上，按每 20 ms 一帧输入带噪合成信号，预热后计 150 帧。个人增强整段处理包含变换、推理和重建，CPU 中位 0.117 ms、P95 0.202 ms，OpenCL 中位 0.238 ms、P95 0.967 ms。这里的耗时与 10 ms 窗口延迟分开计算。小批量下 GPU 唤醒和数据传输有额外开销。

## 复现

准备 Python 3、NumPy、SciPy、PyTorch 与命令行工具 `flac`。将 OpenSLR 的 `dev-clean.tar.gz` 和 `test-clean.tar.gz` 解压到仓库外同一目录下。在仓库根目录运行以下命令。

```sh
corpus=/path/to/LibriSpeech
work=$(mktemp -d)
python3 scripts/voice/heldout.py "$corpus/test-clean" "$work/test"
GOMEET_VOICE_EVAL="$work/test" go test -count=1 -v -run '^TestHeldOutVoice$' ./internal/meeting
go test -run '^$' -bench BenchmarkStream -benchmem ./internal/voice
GOMEET_TEST_OPENCL=1 go test -count=1 -v -run '^TestRealTimeVoice$' ./internal/voice
```

最后一项需要有可用的 OpenCL GPU。重新训练时使用 dev-clean，同一随机种子在不同驱动和硬件上可能产生不同的权重。

```sh
python3 scripts/voice/prepare.py "$corpus/dev-clean" "$work/train.npy"
python3 scripts/voice/train.py "$work/train.npy" "$work/mask.bin" --device cuda --steps 36000
python3 scripts/voice/heldout.py "$corpus/dev-clean" "$work/dev"
cp "$work/mask.bin" internal/voice/mask.bin
GOMEET_VOICE_EVAL="$work/dev" go test -count=1 -v -run '^TestHeldOutVoice$' ./internal/meeting
```

最后两行替换本地嵌入权重并验证。客户端需要重新编译才会使用新权重。
