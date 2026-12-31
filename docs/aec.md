# 扬声器回声消除

Windows 和 Linux x64 上，GoMeet 开麦时自动尝试加载程序同目录的 WebRTC AEC3 组件。它只在本机处理开麦后的输入，既不录音也不上传参考音频。调节语音、共享音频和总音量之后，扬声器实际收到的混合信号会作为参考。来自会议之外的音乐、播放器和系统通知不在这个参考里。仍建议在强混响或音箱过载的环境戴耳机。

采集线程在降噪、个人声音增强和麦克风增益之前处理回声。48 kHz 单声道每 20 ms 的音频按两个 10 ms 块送入 WebRTC Audio Processing 非移动版回声消除器。硬件延迟初值为 20 ms，声学路径由 AEC3 估计。输出回调只复制 PCM，参考队列最多保留 60 ms。切换播放设备后清空旧参考并重建处理器。关闭麦克风会销毁状态。加载或处理失败时仍能使用原有语音链路。设置环境变量 `GOMEET_AEC=0` 可在下次开麦时跳过回声消除，关闭降噪不会关闭 AEC3。

## 构建

- Linux 安装 C++17 编译器、pkg-config、webrtc-audio-processing-1 的开发包，执行 `./scripts/build-aec.sh` 生成 `dist/gomeet-aec.so`。使用系统库的版本在运行时也需要对应的库。
- Linux 发布构建可设置 `GOMEET_AEC_SOURCE=1`，脚本下载并校验 WebRTC Audio Processing 1.3 源码，同时校验并编译该版本指定的 [Abseil 20230125.1](https://codeload.github.com/abseil/abseil-cpp/tar.gz/refs/tags/20230125.1)。两者以静态库链接到组件内，避免依赖构建机的 Abseil 动态库版本。需要 Meson 0.63 以上、CMake、Ninja、curl、pkg-config 和 C/C++ 编译工具。默认使用四个编译任务，设置 `GOMEET_BUILD_JOBS` 可调整。
- Windows 使用 [MSYS2 UCRT64 的 WebRTC Audio Processing 1.x](https://packages.msys2.org/packages/mingw-w64-ucrt-x86_64-webrtc-audio-processing-1)。在 UCRT64 终端执行下面的命令。脚本将 `gomeet-aec.dll` 和所需 DLL 放到 dist 目录。使用编译好的客户端无需安装编译器。请保留随附的许可证文件。

```sh
pacman -S --needed mingw-w64-ucrt-x86_64-{gcc,pkgconf,abseil-cpp,webrtc-audio-processing-1}
./scripts/build-aec.sh
```

## 验证

在 Bash 中用下面的命令运行合成回声测试。测试不会打开音频设备。

```sh
go test -c -o dist/aec.test.exe ./internal/aec
GOMEET_TEST_AEC=1 ./dist/aec.test.exe -test.v
rm dist/aec.test.exe
```

Linux x64、i7-14650HX、静态链接 WebRTC Audio Processing 1.3 的一次测试中，模拟 50 ms 主回声和约 63 ms 反射，收敛后 3 秒内回声能量下降 19.3 dB。重置后单独输入近端合成信号，输出能量变化 -0.3 dB。550 次 20 ms 处理的耗时 P50、P95、P99 依次为 0.120、0.135、0.165 ms。这是人工信号单向测量，未覆盖真人双讲、音箱失真、蓝牙设备和实际房间。
