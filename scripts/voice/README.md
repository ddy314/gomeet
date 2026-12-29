# 实时降噪与个人语音增强

本页介绍默认的 VoiceMask，另见 [SSM 流式增强与实测对照](SSM.md)。[模型权重](../../internal/voice/mask.bin)随客户端编译。通用降噪无需录入。个人模式使用本地声音特征，录制结束后即可用，不需要在线训练或安装 Python。

## 模型

- 每 10 ms 更新一次 20 ms 正弦窗的 1024 点频谱。低频保留单个频点，高频合并，共 64 个频带。特征包括对数功率、相对近期功率的变化、快慢两条幅度包络、幅度波动和两步谱差。全部来自当前和过去的采样。
- 通用分支为 384 → 768 → 768 → 64，预测各频带中所有语音的占比。个人分支将第二层激活与 256 维说话人特征拼接，经过 1024 → 768 → 512 → 64，预测目标说话人的占比。两者联合训练，覆盖独说、重叠语音、频响变化、背景噪声、嗡声和瞬态干扰。通用模式跳过个人分支。
- 录入时用能量和短时周期性筛选有效片段，保留相邻辅音。每 480 ms 有效语音形成一个频谱样本。用最远点初始化、五轮聚类，取最接近各中心的 8 组实测频谱。保存全局均值和这些代表性频谱，丢弃原音与时间顺序。个人分支输入为均值、快慢包络各自与均值之差、当前频谱与最匹配样本之差。旧版以均值代替样本。
- 个人模式逐带取两组预测的较小值，平滑增益并保留非零下限。只进行一次频谱重建，保留混合相位。7.5 kHz 以上沿用末四个频带的平均增益。两种模式的窗口延迟均为 480 个采样点，即 10 ms。
- 共 2,149,248 个参数，为旧版 82,304 个参数的 26.11 倍。权重采用 float32，共 8,596,992 字节。每个 20 ms 音频包的两组输入同时计算。x86-64 可用 AVX2 和 FMA 时复用权重并行计算两个时间步，其他平台可使用 Go 实现。OpenCL 路径在后台初始化和预热，每次提交两个工作组。GPU 等待预算为 3 ms，超时后在 CPU 上用当前输入重算，丢弃迟到的结果。

## 评测

从 [LibriSpeech ASR Corpus](https://www.openslr.org/12/)（© 2014 Vassil Panayotov，[CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)）解码、重采样和提取频谱。仓库不包含录音。按说话人目录名字典序，取 dev-clean 前 32 人每人至多 250 秒做训练，后 8 人用于开发验证。以下使用独立的 test-clean 全部 40 人。

每人第 11 至 19 秒作测试目标。新版从第 20 秒开始分别累计 8 秒和 60 秒有效语音，短录入为长录入的前缀。旧版使用前 8 秒录入，因此旧版对照还包含录入片段和算法的差异。双人混音按目录顺序环形相邻配对，40 对各自轮流作为目标，共 80 次。噪声测试加入白噪声与 119 Hz 嗡声。干扰与目标的均方根幅度相等。用客户端麦克风处理代码补偿算法延迟后，比较与干净目标之间的平均 SI-SDR（dB，越高越好）。未计入声卡、Opus 和网络。

| 场景 | 旧版传统降噪 | 旧版个人增强和传统降噪 | 新版通用 | 新版个人 8 秒 | 新版个人 60 秒 |
| --- | ---: | ---: | ---: | ---: | ---: |
| 双人混音 | 0.00 | 2.81 | 0.01 | 3.71 | 3.71 |
| 白噪声和嗡声 | 1.57 | 5.18 | 3.87 | 7.68 | 7.79 |
| 干净独说 | 33.90 | 23.67 | 62.84 | 27.69 | 29.15 |

80 次双人混音中，60 秒录入有 77 次超过通用模式、42 次超过 8 秒录入。换成干扰者的特征，目标平均得分降到 −5.26 dB。干净独说时，通用模式保真度更好。这些结果来自英文朗读和人工混音。说话人与录音设备、录音环境的差异可能同时起作用。真实中文会议、远场混响、多人同室和其他模型还需独立对比。

Linux、i7-14650HX 与 RTX 4060 Laptop 上，每 20 ms 输入一帧带噪合成信号，预热后测 150 帧。以下耗时包括变换、推理和重建，另有上文的窗口延迟。连续运行 CPU 基准时两个模式均为每帧零堆分配。

| 模式 | CPU 中位 / P95 | OpenCL 中位 / P95 |
| --- | ---: | ---: |
| 通用 | 0.269 / 0.551 ms | 0.257 / 0.322 ms |
| 个人 | 0.451 / 0.955 ms | 0.363 / 0.445 ms |

这轮测试中，显卡没有其他重负载，两个模式各 150 帧均由 OpenCL 完成，与 CPU 输出的最大采样差值小于 7 × 10⁻⁸。游戏或视频处理占满 GPU 时可能触发 3 ms 超时，后续改用 CPU。客户端默认使用 CPU。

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
python3 scripts/voice/train.py "$work/train.npy" "$work/mask.bin" --device cuda --steps 30000
python3 scripts/voice/heldout.py "$corpus/dev-clean" "$work/dev"
cp "$work/mask.bin" internal/voice/mask.bin
GOMEET_VOICE_EVAL="$work/dev" go test -count=1 -v -run '^TestHeldOutVoice$' ./internal/meeting
```

最后两行替换本地嵌入权重并验证。客户端需要重新编译才会使用新权重。
