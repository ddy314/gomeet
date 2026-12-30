# 通话链路测量

## 实际中继与合成负载

用一台 Linux 笔记本上的两个 GoMeet 客户端经北京中继互通，以同一个单调时钟记录时间。CPU 为 i7-14650HX，GPU 为 RTX 4060 Laptop。视频编码使用 NVENC，窗口解码使用 CUDA。基线为 `4d54390`，服务端和客户端配置保持不变。以下数据不含真实麦克风、声卡、显示器和两台异地设备之间的时钟差。

### 10 秒压力测试

| 场景 | 旧版 | 新版 |
| --- | ---: | ---: |
| 连续丢两包，语音延迟 P50 / P95 | 206 / 237 ms | 90 / 91 ms |
| 同场景，语音补发记录 / 丢包掩蔽帧 | 26 / 11 | 0 / 1 |
| 同场景，已解码语音首尾间的序号缺口 | 0 | 0 |
| 同场景，1080p 共享收到的画面 | 600 | 600 |
| 同场景，视频记录总字节数 | 487,726 | 208,460 |
| 视频写入限速，语音延迟 P50 / P95 | 60 / 75 ms | 59 / 72 ms |
| 同场景，语音序号缺口 / 丢包掩蔽帧 | 4 / 15 | 0 / 0 |
| 同场景，画面延迟 P50 / P95 | 709 / 769 ms | 64 / 144 ms |
| 同场景，观测帧率 | 28.1 fps | 53.2 fps |
| 同场景，最终分辨率 | 1920 × 1080 | 1280 × 720 |

- 第一组在 SRTP 加密后、进入 QUIC 前，每 25 个麦克风数据报丢弃相邻两个。每版均丢 40 个。视频是简单移动色块。新版发出 604 条视频记录，其中 594 条走数据报。记录大小不含外层传输开销。前向纠错会增加语音流量。
- 第二组在移动区域叠加固定种子的噪声，对视频写入单独施加相当于 2.4 Mbps 的串行等待。没有改变系统网络，也没有限制语音带宽。新版每秒观测到 27、25、59、60、60、61、60、60、60、60 帧。收益包含降低分辨率和码率带来的变化，切换时有一次解码器预热。
- 语音从发包到对端 Opus 解码计时，视频从提交合成图像到对端读出帧号计时。序号只统计窗口内已匹配的首尾之间，未计入边界处仍在途的包。丢包掩蔽帧可能随后补回原始语音。以上各一轮，不代表任意网络下的保证。
- 另一次共享期间模拟 400 ms 双向修复受阻，两版均恢复了连续 80 帧。新版停止共享和丢失第一次停止通知的测试通过。

### 未人为限速或丢包

以下是独立运行的合成测试。语音关闭降噪，40 个标记从采集回调到远端解码计时。视频分别观测 3 秒。

| 场景 | 旧版 P50 / P95 | 新版 P50 / P95 |
| --- | ---: | ---: |
| 纯语音 | 58.7 / 86.4 ms | 56.1 / 67.3 ms |
| 共享时的语音 | 55.2 / 70.0 ms | 60.0 / 69.7 ms |
| 720p 摄像头，30 fps | 51.6 / 52.8 ms | 50.7 / 52.7 ms |
| 1080p 共享，60 fps | 53.9 / 55.7 ms | 53.5 / 55.2 ms |
| 1440p 共享，60 fps | 58.9 / 60.6 ms | 58.1 / 60.5 ms |

正常网络下没有一致的延迟优势。新版另一次测量中，共享时语音为 62.2 / 74.5 ms，1440p 收到 177/180 帧，P95 为 81.3 ms。16 秒合成音调命中计数从 791 / 790 变为 776 / 776，读出次数随播放时钟校正而变化，不能直接当作丢包数。开发过程中还出现过一次共享时语音 P95 达 378 ms 的长尾。此后加入了修复积压时的波形交叠，仍需在不同网络和真实设备上长时间验证。

## 本机性能

- pprof 在本地回环 1080p 共享中采样，稳态分别观察到 180/180 帧。两次进程运行 4.65 / 4.78 秒，Go CPU 样本为 1.50 / 1.29 CPU 秒。`readAVI` 自身累计分配从约 664.28 MiB 降至 5.95 MiB。这里统计分配总量，不等于峰值内存。合成源每次新建 RGBA 图像，仍占新版采样分配的约 98%。FFmpeg 子进程和 GPU 工作不计入 Go CPU 样本。回环延迟 P95 从 9.84 变为 9.96 ms。
- 1024 通道 SSM 状态更新和 FiLM 调制使用 AVX2。相同输入的标量实现每次 1296–1326 ns，向量化实现约 205 ns。完整 SSM 每对音频步约 162–169 µs，零堆分配。加速倍数只适用于状态更新，默认 VoiceMask 与实验性 SSM 保持独立。
- Linux 自动全屏测试使用 RTX 4060 Laptop 和虚拟 Wayland 显示器。两轮各提交 240 个 1080p H.264 单元，按 60 fps 送入，分别在 0.88 和 0.80 秒完成接管。禁用 Vulkan 驱动后，组件分别在 0.14 和 0.15 秒内退出，未接管画面。第 60 帧起每 30 帧抽样，Go 等待队列均为空。没有测量物理屏幕的呈现时间或驱动内部拷贝。
- Windows 自动探测的解码器使用 [Media Foundation H.264 MFT](https://learn.microsoft.com/en-us/windows/win32/medfound/h-264-video-decoder)、D3D11 视频处理器和 [MyGo 共享纹理](https://github.com/egoist/mygo/blob/v1.0.0-beta.18/ui/video/picture_windows.go)。Go 客户端和 C++ 解码器在 Linux 上完成 x64 交叉编译，待真机验证。MyGo 的 [Linux 播放器](https://github.com/egoist/mygo/blob/v1.0.0-beta.18/ui/video/gst_linux.go) 内部有 DMA-BUF 导入路径，公开的播放器输入与会议实时 H.264 包不同。GoMeet 的 Linux 直接显示目前仅限独立全屏窗口。

## 复测

在仓库根目录运行。第一项需要有权使用的中继配置，会创建临时房间。其余测试在本机运行。旧版比较需要把 `network_probe_test.go` 放到旧版源码目录，并将视频队列的发送函数接到同一个 `session.writeMedia` 测试钩子上。

```sh
GOMEET_LIVE_PROFILE=/path/to/client.json GOMEET_NETWORK_TRACE=1 \
  go test -count=1 -v -run '^TestLiveNetworkTrace$' ./internal/meeting
go test -bench 'Recurrence|InferSSM' -benchmem ./internal/voice/cpu
mkdir -p dist/checks
GOMEET_VIDEO_LATENCY=1 go test -count=1 -v -run '^TestLocalVideoLatency$/screen1080' \
  -o dist/checks/meeting.test -cpuprofile=dist/checks/cpu.pprof \
  -memprofile=dist/checks/alloc.pprof -trace=dist/checks/run.trace ./internal/meeting
go tool pprof -top dist/checks/meeting.test dist/checks/cpu.pprof
go tool pprof -top -alloc_space -nodefraction=0 dist/checks/meeting.test dist/checks/alloc.pprof
go tool trace dist/checks/run.trace
```

Linux 可选 GPU 测试会打开全屏窗口。

```sh
./scripts/build-present.sh
go test -c -o dist/vcodec.test ./internal/vcodec
GOMEET_PROBE_PRESENT=1 ./dist/vcodec.test -test.v -test.run '^(TestGPUPresenter|TestPresenterWithoutVulkan)$'
```
