# GoMeet 媒体组件

下载 [GoMeet 完整客户端](https://github.com/ddy314/gomeet/actions/workflows/check.yml) 时，选择成功构建中的 GoMeet-Windows-x64 或 GoMeet-Linux-x64。把所有文件解压到同一目录，另行放入私下收到的 client.json。请勿把配置或会议录音上传到仓库。Windows 运行 GoMeet.exe，Linux 给 gomeet 加上执行权限后运行。升级前退出旧客户端，保留配置，成套替换程序和库。

## 视频怎么处理

程序在同一进程加载同目录的 gomeet-media 动态库。Go 负责会话、帧队列、码率决策和播放，C++ 负责解码、颜色转换及编码器控制。仅针对 GoMeet 使用的 H.264 访问单元构建。没有打包 FFmpeg 命令行程序、解封装器、网络输入和通用滤镜。兼容路径仍能调用外部 FFmpeg。

| 用途 | Windows 11 x64 | Linux x64 |
| --- | --- | --- |
| 桌面 | 支持的整屏走 DXGI、D3D11 视频处理器和 NVENC。窗口或设备不匹配时走 Windows Graphics Capture | Wayland 门户授权，PipeWire 和 GStreamer 优先协商硬件路径，失败时改用普通门户采集 |
| 摄像头 | Media Foundation 采集，RGBA 经主存送编码器 | GStreamer 或 V4L2，按设备能力选择 |
| 通用编码 | NVENC、Media Foundation、OpenH264 | NVENC、VA-API、OpenH264 |
| 远端共享和摄像头 | Media Foundation、D3D11 共享纹理、MyGo | VA-API、DMA-BUF、MyGo Vulkan |
| 直显不可用 | D3D11VA 或软件解码后上传 | CUDA、VA-API 或软件解码后上传 |

程序等到能绘制首张纹理后才切换。Linux 的 DRM 格式、修饰符和显卡必须能互操作，Windows 需要能在同一适配器上打开纹理。窗口和全屏共用画面。直接导入消除了解码图像通过 CPU 回传的步骤，显卡内部仍可能转换或复制纹理。跨显卡、通用编码和普通上传路径可能经过主存。DXGI 路径未单独叠加硬件光标。相同尺寸和帧率下，支持热更新的编码器可直接调节码率。改变尺寸、帧率或驱动拒绝更新时会重建编码器，画面可能短暂停顿。

Linux 需要 GTK 4、中文字体、PulseAudio 或 PipeWire-Pulse。桌面共享需要 PipeWire 和对应桌面的 xdg-desktop-portal 后端。发行版还需提供 libstdc++、libva、libva-drm 和 libdrm。在 Ubuntu 24.04 可用 `sudo apt install libva2 libva-drm2 libdrm2 libstdc++6 libatomic1` 补齐视频组件依赖。即使仅用软件解码也需要加载这些库。GStreamer 采集需要相应的 PipeWire、视频源、H.264 解析和编码插件。参见 [PipeWire 说明](https://github.com/ddy314/gomeet/blob/main/docs/pipewire.md) 和 [AEC3 说明](https://github.com/ddy314/gomeet/blob/main/docs/aec.md)。

## 从源码构建

仓库根目录使用 go.mod 指定的 Go 工具链。主程序可用 CGO_ENABLED=0 编译。首次编译本地库需要下载源码。可用 GOMEET_BUILD_CACHE 指定源码缓存，GOMEET_BUILD_JOBS 控制并发。已有对应版本的库时设置 GOMEET_PREBUILT=1 可以跳过媒体库构建，Windows 脚本仍会尝试编译 SDK 组件。请检查 dist 下是否有全部组件，脚本允许缺少某些开发包时仅构建可用部分。

### Linux

Ubuntu 24.04 可按以下方式构建本机组件。此脚本同时生成 Windows 主程序，Windows 的配套 DLL 需要单独构建。

```sh
sudo apt-get install build-essential nasm pkg-config libva-dev libdrm-dev curl xz-utils \
  libpipewire-0.3-dev libgstreamer-plugins-base1.0-dev libgstreamer1.0-dev libabsl-dev meson ninja-build
GOMEET_AEC_SOURCE=1 ./scripts/build.sh
```

### Windows

安装 Visual Studio 的 C++ 桌面开发工具、Windows SDK 及 MSYS2。在 UCRT64 终端安装下列依赖。回到 PowerShell，在仓库根目录运行 `./scripts/build.cmd`。MSYS2 安装在非默认路径时设置 MSYS2_ROOT。

```sh
pacman -S --needed make diffutils nasm curl tar gzip xz mingw-w64-ucrt-x86_64-{gcc,pkgconf,abseil-cpp,webrtc-audio-processing-1}
```

### 组件源码和替换

[构建脚本](https://github.com/ddy314/gomeet/blob/main/scripts/build-media.sh) 包含源码校验值、配置和链接参数。[C++ 接口](https://github.com/ddy314/gomeet/tree/main/native/media) 使用以下组件，许可证随构建产物提供。

- [FFmpeg 8.1.4](https://ffmpeg.org/releases/ffmpeg-8.1.4.tar.xz) 的 libavcodec、libavutil 和 libswscale，LGPL 2.1 或更高版本。
- [OpenH264 2.6.0](https://codeload.github.com/cisco/openh264/tar.gz/refs/tags/v2.6.0)，BSD 2-Clause。
- [nv-codec-headers 13.0.19.0](https://codeload.github.com/FFmpeg/nv-codec-headers/tar.gz/refs/tags/n13.0.19.0)，使用驱动接口头文件。

要替换或修改编解码组件，可使用相同提交的脚本和源码，修改对应的源码目录后重新链接 gomeet-media，退出应用后替换同名库。Linux 原生运行 ./scripts/build-media.sh，安装 MinGW-w64 后加 --windows 可交叉编译 Windows 库。GOMEET_VIDEO_ENCODER=openh264 和 GOMEET_VIDEO_DECODER=software 可强制使用软件路径。GOMEET_MEDIA=cli 可用于对比已安装的外部 FFmpeg。

### 验证

在 Bash 中运行以下测试，测试程序和库必须在同一目录。首项在清空可执行程序搜索路径后收发合成视频。第二项仅用于具备 VA-API 和 Vulkan 的 Linux 设备，在离屏目标检查左右半幅的黑白像素。第三项在无外部程序的回环会议中检查双视频、停止共享后继续语音、丢包补发和关键帧恢复。

```sh
go test -c -o dist/codec.test.exe ./internal/vcodec
GOMEET_CHECK_INSTALL=1 ./dist/codec.test.exe -test.run '^TestInstalledMedia$' -test.v
GOMEET_TEST_DMABUF=1 ./dist/codec.test.exe -test.run TestNativeDMABUF -test.v
go test -c -o dist/meeting.test.exe ./internal/meeting
GOMEET_CHECK_INSTALL=1 ./dist/meeting.test.exe -test.run '^TestPackagedCall$' -test.v
```
