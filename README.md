# GoMeet

GoMeet 是面向 Windows 11 和 Linux 的小型会议应用。最多 6 人可以一起语音通话、开摄像头、共享屏幕和电脑声音。使用同一台服务器的朋友只要交换 9 位会议号就能入会，无需注册。

![GoMeet 首页](docs/home.png)

## 从源码运行

向服务器管理员私下索取 **`client.json`**。它含有服务器地址、证书和访问密钥。请只发给可信的参会人，勿上传到公开仓库。编译程序时无需提供它。

### Windows 11 x64

安装 [Git](https://git-scm.com/downloads)、[Go](https://go.dev/dl/)（版本见 [go.mod](go.mod)）和带 libx264 的 [FFmpeg](https://ffmpeg.org/download.html)。在 PowerShell 中运行以下命令。

```powershell
git clone https://github.com/ddy314/gomeet.git
cd gomeet
.\scripts\build.cmd
```

把收到的 `client.json` 放入 `dist`，双击同目录下的 **`GoMeet.exe`**。视频收发需要在 PATH 中能找到 `ffmpeg.exe`，也可以把它放在程序旁边。只用语音可以省略 FFmpeg。

以后退出 GoMeet，在仓库目录运行 `git pull --ff-only`，再运行 `.\scripts\build.cmd`。更新会保留配置。已安装 Visual Studio 的 C++ 桌面开发工具和 Windows SDK 时，脚本还会生成 GPU 直接显示组件。

### Linux x64

安装 Git、Go、GTK 4、中文字体、PulseAudio 或带 PulseAudio 兼容服务的 PipeWire。视频收发需要带 libx264 的 FFmpeg。Wayland 共享需要 PipeWire 和桌面环境对应的 xdg-desktop-portal 后端。共享电脑音频还需要 `pw-record`、`pw-dump` 和 `pw-link`。

```sh
git clone https://github.com/ddy314/gomeet.git
cd gomeet
./scripts/build.sh
```

脚本同时生成 Linux 和 Windows 客户端。安装 C++17 编译器、pkg-config 和 libmpv 开发包后，脚本还会生成 Linux 的 GPU 全屏组件。把 `client.json` 放在 `dist/gomeet` 旁边，运行 `./dist/gomeet`。开发时可指定其他路径，例如 `GOMEET_PROFILE=/path/to/client.json go run .`。

## 开始通话

1. 双方打开配置好同一台服务器的新版 GoMeet。旧版的邀请链接和会议号无法使用。
2. 发起人填写昵称，点击 **新建会议**，再点左上方的 **复制会议号**。屏幕上每 3 位一组，复制出来是连续的 9 位数字。
3. 朋友输入或粘贴会议号，点击 **加入会议**。
4. 默认静音入会。点击麦克风图标或按 **Ctrl+M** 说话。发言人的头像会显示绿色光环。

底部从左到右依次为麦克风、音频设备、摄像头、共享屏幕、播放音量、离开会议。悬停显示操作名称，键盘也可以聚焦按钮。

![六人语音会议](docs/room.png)

发起人离开后，其他人可以继续通话。最后一人离开时，服务器关闭房间，会议号随即失效。

## 摄像头与屏幕共享

- 点击摄像头图标 使用摄像头。Windows 使用首个 DirectShow 视频设备，Linux 默认打开 `/dev/video0`。
- 点击带向上箭头的屏幕图标，选整个屏幕或窗口和画质，再点 **开始共享**。Linux 会弹出系统选择器。
- 点击停止图标 或关闭被共享的窗口，会议号、麦克风和摄像头保持不变。观看者退出共享全屏，回到原会议。双方都更新后，即使服务器仍是旧版，客户端也会确认共享状态，并在通知丢失时重发。
- 看共享时，点 **全屏**、双击画面或按 **F11**。全屏只显示共享画面。向上滚动放大，向下滚动缩小。内置播放器支持以鼠标位置为中心放大至 300%，也可以拖动和捏合。按 **Ctrl+0** 让画面适应窗口，按 **Esc** 退出全屏。只想收起成员列表时使用全屏按钮旁的专注模式。
- **共享电脑音频** 每次默认关闭。打开后，即使只分享一个窗口，其他应用的播放声和通知也可能被听见。GoMeet 排除自己的通话声音，麦克风由静音键单独控制。只想让对方听视频时，保持麦克风静音即可。
- 共享中可在顶部单独开关电脑音频。停止共享或停用电脑音频会关闭声音采集。系统无法隔离应用声音时，会保留画面并提示。开麦时建议戴耳机，避免扬声器的声音透过空气传回麦克风。

![共享选项](docs/share.png)

| 共享画质 | 两人会议目标上限 | 建议 |
| --- | --- | --- |
| 流畅 | 720p，30 帧/秒 | 网络或设备负担较重时使用 |
| 高清（默认） | 1080p，60 帧/秒 | 日常演示和视频 |
| 精细 | 1440p，60 帧/秒 | 代码和小字较多的桌面 |

共享画面保留源窗口的宽高比。采集按照目标帧率的时间间隔调度，处理跟不上时优先保留新帧。支持时，编码端按帧长度读取 H.264 数据，静止桌面的最后一次更新也可立即送出。多人参会时自动降低码率和分辨率，同时开摄像头和共享时优先保证共享画面。实际帧率取决于采集源、编解码能力和网络。

### 视频硬件加速

默认自动探测。摄像头和共享画面都支持 H.264 硬件编解码。FFmpeg 和驱动支持时，缩放、颜色转换及 MJPEG 摄像头解码也可交给显卡。

- **Windows 11** 共享整块显示器时，优先尝试 DXGI 和 D3D11 纹理直接送入 NVENC、AMF 或 QSV。窗口、无法确认显示器映射或硬件不兼容时使用 Windows Graphics Capture。
- **Linux** 可选安装 GStreamer 的 `gst-launch-1.0`、`gst-inspect-1.0` 和 PipeWire、H.264 解析、VA 或 NVIDIA 插件。硬件探测通过后，通过桌面门户授权的 PipeWire 连接采集，尝试导入 DMA-BUF 或上传共享内存帧。此路径只把编码后的画面传给 Go。缺少相关工具或未通过探测时使用原有的桌面门户采集与 FFmpeg 编码。
#### 观看端默认自动选择 GPU 直接显示

直接启动客户端即可。GoMeet 会在程序所在目录查找对应组件，用收到的视频检测当前驱动能否直接显示。硬件路径就绪前，内置播放器继续工作。

| 平台 | 自动尝试的场景 | 同目录组件 |
| --- | --- | --- |
| Windows 11 | 远端摄像头和屏幕共享，窗口与全屏均支持。Media Foundation 硬解后，GoMeet 验证 D3D11 共享纹理能否在观看端打开，交给 MyGo 绘制。 | `gomeet-texture.exe` |
| Linux | 全屏观看远端共享时打开独立的 Vulkan 窗口。要求 libmpv 支持 gpu-next，并确认解码输出是 Vulkan、VA-API 或 NVDEC 的硬件表面。普通窗口和摄像头继续使用内置播放器。 | `gomeet-present` |

组件只接收压缩视频。组件缺失、硬件不兼容、启动超时或播放停滞时，GoMeet 自动使用内置播放器。切换回来时要等下一个完整关键帧。内置播放器通过 FFmpeg 在 Windows 尝试 D3D11VA，在 Linux 尝试 CUDA 或 VA-API，再回退到软件解码。请保留 FFmpeg。

常规构建会尝试编译本平台的组件，缺少开发工具时主程序仍可使用。也可以从 [GitHub Actions](https://github.com/ddy314/gomeet/actions/workflows/check.yml) 成功的构建下载对应平台的产物。移动客户端时请把组件一起带上。

如需排查兼容问题，Windows 设置 `GOMEET_MYGO_D3D11=0`，Linux 设置 `GOMEET_GPU_FULLSCREEN=0` 可只关闭直接显示，保留 FFmpeg 硬解。移除变量后恢复自动检测。

如果共享失败或出现花屏，可在启动前设置环境变量，分别排查采集（`GOMEET_SCREEN_CAPTURE=compat`）、编码（`GOMEET_VIDEO_ENCODER=libx264`）和解码（`GOMEET_VIDEO_DECODER=software`）。移除变量后恢复自动探测。

## 音频与设置

通话时点底部的扬声器图标，分别调整 **会议人声**（其他人的麦克风）和 **共享声音**（其他人随屏幕共享的电脑音频）。看演示时可以把人声调到 60%，共享声调到 150%。两路都支持 0% 到 200%，中点为原始音量。拖动立即生效，关闭面板自动记住。**重置音量** 只把这两路恢复到 100%。

![会中独立调节人声和共享声音](docs/volume.png)

这两个滑块只影响自己的播放，不会改变发给对方的声音，也不会开启麦克风或电脑音频共享。每一路设为 0% 时仍会跟上实时进度，恢复音量后直接听当前内容。如果对方已经把多种声音混进同一个麦克风，滑块无法将它们拆开。

点击麦克风旁的 **⌃**，分别选择扬声器和麦克风。勾选项是当前设备，选择保存在本机。插拔耳机后，可以打开 **音频设置 → 刷新设备**。建议佩戴耳机以减少回声。

![通话中的设备菜单](docs/call-devices.png)

**设置 → 音频** 里还保留了 **输出音量**（两路混合后的总音量）和 **输入音量**（自己的麦克风），范围也为 0% 到 200%。通话中可以试听，点 **保存** 记住设置，点 **取消** 撤销。设置页的 **重置音量** 会让全部四个滑块回到 100%。

![音量调节](docs/audio-settings.png)

- **麦克风降噪** 默认开启，无需录音即可使用通用降噪。关闭降噪也会关闭个人语音增强。电脑音频走独立的单声道音轨。
- 音量只影响 GoMeet。输入音量调至 0% 时，麦克风仍可处于开启状态。要释放麦克风，请点 **静音**，此时仍能听到其他人。
- 开麦后若设备连续 3 秒没有提供采样，GoMeet 会尝试重新打开一次。手动静音、停用音频后不会自动开麦。播放设备无响应时，应用会间隔重试。对方开麦后连续 4 秒没有语音帧时，客户端也会给出提示，方便区分设备和传输问题。
- **停用电脑音频** 关闭收音和播放，保留会议连接。重新启用后需要手动开麦。
- 点击右上角齿轮，在 **常规** 里设置入会时静音、是否显示会议时长和离开前确认。

### 我的声音（实验性）

想在嘈杂环境中突出自己的声音，可以在入会前录入声音特征。通用降噪和个人语音增强共用一个模型，只处理麦克风。

1. 在 **设置 → 音频** 选择通话用的麦克风。进入 **我的声音**，在安静处点 **开始录制**。保持平时的距离，自然聊天或跟着提示朗读，试着变换语速和语调。
2. 满 **8 秒有效语音** 可以提前完成，满 **60 秒** 自动完成。停顿时进度可能暂停，整个录制最多 3 分钟。旧版特征仍可用，重新录制后可以保留多组声音特征。
3. 录制成功后会选中 **个人语音增强**。点 **保存** 生效。通话中可切换回通用降噪。换麦克风后建议重新录制。
4. 默认使用 CPU。可选的 **GPU 加速** 需要显卡驱动支持 OpenCL。加载驱动期间、设备不可用或推理超时时，当前音频交给 CPU 处理。
5. 需要试用新模型时，打开 **SSM 流式增强（实验性）** 并保存。它结合前面的声音，调整各频段的音量和相位。可单独用于降噪，也可配合个人语音增强。关掉此项即可换回默认的 VoiceMask。切换模型无需退出会议或重新录音。

![我的声音设置](docs/voice.png)

原始录音不写入文件。平均频谱、8 组代表性频谱和说话人编码器生成的 128 维特征只保存在本机用户目录的 `GoMeet/settings.json`，不发给服务器或朋友。该文件含个人信息，请勿转发。点 **删除 → 保存** 可移除特征。

两种模型的窗口延迟均为 10 毫秒。在安静的房间里可以只用通用降噪。个人增强可能改变音色，特别是两人声音相近或录入环境嘈杂时。它不能保证隔绝旁人的声音。需要保密时请静音。详见 [VoiceMask](scripts/voice/README.md) 和 [SSM 模型对照与延迟测试](scripts/voice/SSM.md)。

## 自行部署

桌面端使用 [MyGo](https://github.com/egoist/mygo) 绘制界面，以 [Pion WebRTC](https://github.com/pion/webrtc) 传输 Opus 音频和 H.264 视频。GoMeet 服务器在内存中管理房间，转发信令和加密媒体包。客户端优先通过 QUIC 连接，入会时 UDP 不可用会尝试同一端口的 TCP/TLS。无需 Tailscale、Cloudflare Worker 或公共 STUN 服务。

新版服务器与每个客户端分别协商协议，允许同一房间混用新旧客户端。`gomeet/2` 用二进制封装加密媒体，保留原有信令和加密方式。以 26 字符成员标识和 4096 字节密文为例，有序流中的一条记录从 5528 减至 4126 字节，不含底层传输开销。服务器为语音等实时小包单独排队，并为静音、停止共享等控制消息保留队列空间。

### 传输与网络适配

双方均为新版且两端都使用 QUIC 时，启用以下策略。旧客户端和 TCP 连接沿用有序视频传输。

- 小型 H.264 差分帧可以通过 QUIC Datagram 发送。分成两到三片时额外发送一片异或校验，可恢复任意一片丢失。关键帧、大帧、语音补发期间或包预算不足时走可靠流。两条路径按视频轨道分别排序，遇到缺口最多预留约 28 毫秒等待，超时后丢弃残帧。
- 客户端约每 480 毫秒反馈一次丢包、到达抖动和视频延迟变化。持续拥塞时优先压低视频码率和分辨率，再降低帧率。两人高清共享最低可到 540p 30 帧。稳定 15 秒后尝试逐级恢复。切档可能短暂停帧，语音和共享权限保持不变。
- [测试方法和测量结果](docs/performance.md)

### 语音传输

- 客户端每 20 毫秒编码一帧 Opus。连续约 200 毫秒接近无声时，编码码率从 48 kbps 降至 16 kbps，检测到声音的第一帧即恢复。麦克风静音时停止采集。
- 语音通过 QUIC 数据报传输时，麦克风使用重复码前向纠错。通常随包携带前一帧密文，连接初期和突发丢包时可携带最多三帧历史密文，受 740 字节上限约束。视频单独排队发送。
- 双方都更新后，接收端发现连续丢包时会请求补发。发送端在内存中为每位参会人保留最近 32 帧加密麦克风数据，每次最多补发 25 帧（约半秒）。静音或切换麦克风后，旧音频不再补发。补发期间暂时降低视频发送速率。
- 短时中断后，补回的语音按原顺序播放。正常语音会暂时滞后，安静时逐步追上。若缺失部分无法补回，继续播放后面的语音。长时间断网仍可能漏字或断线。
- UDP 接收端把人声和连接控制包排在视频分片前面。人声初始播放缓冲为 30 毫秒，新版根据原始包的到达情况在 18、30、50 和 70 毫秒间调节。电脑共享声音初始缓冲为 40 毫秒。检测到晚到包后，可在后续缺帧时用 Opus 补偿并多留一些等待时间，只要后续语音还没播放，迟到的原帧仍有机会补回。普通抖动的目标缓冲上限为 80 毫秒。集中到达的补发语音会使用更大的临时缓冲，最多容纳 36 帧。网络恢复后，通过时钟校正、安静片段缩短和相似波形交叠逐步减少额外缓冲。播放设备启动及长暂停后另留 10 毫秒余量。实际通话延迟还受网络和音频设备影响。
- TCP 回退时保留按序播放，初始缓冲 40 毫秒，能容纳最多 28 帧的短时积压。

### 服务器

安装 [go.mod](go.mod) 指定版本或更新版本的 Go。在使用 systemd 的 Ubuntu 服务器上放行 **UDP 和 TCP 47891**。在项目根目录运行以下命令。

```sh
CGO_ENABLED=0 go build -trimpath -o gomeet-server ./cmd/gomeet-server
sudo ./scripts/install-server.sh ./gomeet-server
systemctl status gomeet
```

安装脚本首次运行时生成 `/etc/gomeet/server.json`，并设置开机启动。升级时保留该文件。重新安装会重启服务并结束正在进行的会议。

将示例地址替换成服务器的公网 IPv4 地址，导出客户端配置。

```sh
umask 077
sudo /usr/local/bin/gomeet-server -identity /etc/gomeet/server.json -client 203.0.113.10:47891 > client.json
```

通过安全渠道将 `client.json` 交给参会人。**含私钥的 `server.json` 只保留在服务器上。** 持有客户端配置的人能建会，知道会议号后也能加入现有会议。

## 代码结构

| 目录 | 内容 |
| --- | --- |
| `internal/desktop` | 窗口、音频设置、资源和界面测试 |
| `internal/meeting` | 会话、音视频传输、降噪、混音和播放缓冲 |
| `internal/voice` | 个人语音特征、流式增强和可选的 OpenCL 推理 |
| `internal/capture` | Windows DXGI、Windows Graphics Capture 与 Linux 桌面门户 |
| `internal/loopback` | Windows 进程回环和 Linux PipeWire 应用播放流 |
| `internal/vcodec` | 摄像头输入、FFmpeg 和 GStreamer 视频编解码 |
| `internal/relay` | 房间管理与加密连接 |
| `cmd/gomeet-server` | 服务器入口和配置导出 |
| `scripts` | 通用客户端构建和服务器安装 |
| `worker` | 旧版信令服务，新版不使用 |

## 测试

本地测试使用回环服务器和合成音画，覆盖建会、复制会议号、多人通话、设备切换、房间隔离和 TCP 回退。安装 FFmpeg 后还会测试屏幕与摄像头同时发送、电脑音频开关和视频解码。

```sh
go vet ./...
go test ./...
go test -race ./...
```

以下基准分别测量合成画面的编码、解码和内存中的媒体封包收发，不包含网络往返与界面显示。硬件不可用时相应项目会跳过。Linux 上可运行 `GOMEET_TEST_GSTREAMER=1 go test -count=1 -v -run '^TestPipeWireProbe$' ./internal/vcodec`，验证 GStreamer 能否通过硬件探测。

```sh
go test -run '^$' -bench '^BenchmarkGPUEncode$' -benchtime=240x ./internal/vcodec
go test -run '^$' -bench '^BenchmarkReceive$' -benchtime=1x ./internal/vcodec
go test -run '^$' -bench '^BenchmarkMediaStream$' -benchmem ./internal/relay
```

在装有 PipeWire 工具的 Linux 上可运行 `GOMEET_TEST_PIPEWIRE=1 go test -count=1 ./internal/loopback`，通过独立虚拟音频服务器验证进程排除。已安装 WirePlumber、PipeWire-Pulse 和 pacat 时，可额外设置 `GOMEET_TEST_PULSE=1` 验证多路播放流和端口重建。

以下可选测试会连接指定的服务器，创建临时房间，验证双向语音、长时间静音后的恢复、会议号失效和视频收发。`TestLiveReceiveBalance` 用两种频率核对麦克风和共享声音能独立调节。`TestLiveSpeechOutage` 会在共享 1080p 合成画面时通过测试客户端主动丢弃 400 毫秒语音，核对接收端实际解码的连续帧。`TestLiveStopShare` 会丢弃第一次停止通知，核对手动停止和关闭被共享窗口后会议号不变且双向通话继续。测试使用合成图像和声音，不打开真实的屏幕、摄像头或麦克风。

```sh
GOMEET_LIVE_PROFILE=/path/to/client.json go test -run '^TestLive' -timeout 120s -count=1 -v ./internal/meeting
```

### 测量播放延迟

同一台电脑同时运行两个合成客户端，用同一个单调时钟计时。语音测试关闭降噪，分别在纯通话和共享期间，从采集回调到对端解码测量 40 次变调。视频测试从合成画面提交到对端读出 NV12 像素，分别测 720p 摄像头、1080p 和 1440p 共享。首帧启动时间和 3 秒稳态样本单独报告。结果不包含真实采集设备、扬声器和显示器延迟。

```sh
# 本地回环
GOMEET_VIDEO_LATENCY=1 go test -count=1 -v -run '^TestLocalVideoLatency$' ./internal/meeting
# 经自行配置的中继，会产生网络流量
GOMEET_LIVE_PROFILE=/path/to/client.json GOMEET_PROBE_PLAYOUT=1 GOMEET_PROBE_VIDEO=1 \
  go test -count=1 -timeout 120s -v -run '^TestLive(PlayoutLatency|VideoLatency|ReceiveBalance)$' ./internal/meeting
```
