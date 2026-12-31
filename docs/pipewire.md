# Linux 原生采集

在 GoMeet 可执行文件旁放置以下三个独立组件。Go 通过 purego 加载，主程序可保持 `CGO_ENABLED=0`。构建脚本为 `./scripts/build-pipewire.sh`，需要 C 编译器、Linux 内核接口头文件、pkg-config、PipeWire 和 GStreamer 1.x 的开发包。在 Debian 系发行版上可安装 `gcc linux-libc-dev pkg-config libpipewire-0.3-dev libgstreamer1.0-dev libgstreamer-plugins-base1.0-dev`。

| 组件 | 功能 | 运行条件 |
| --- | --- | --- |
| libgomeet-pw.so | 共享其他应用的播放声 | PipeWire 服务和 libpipewire-0.3 |
| libgomeet-gst.so | 进程内采集、缩放、编码，按帧输出 H.264 | GStreamer 应用、视频、解析及相应编解码插件 |
| libgomeet-v4l2.so | 摄像头后备采集 | V4L2 单平面 MMAP 设备，MJPEG 或 YUYV |

## 电脑音频

开启后创建私有的双声道流，关闭默认连接，只建立被动链接。确认播放节点、客户端身份和实际端口后，转为 48 kHz 单声道，每次提供 10 ms 音频。首次连接等候 120 ms 供 WirePlumber 配置端口。应用退出或切换时重查连接。停止共享会销毁录制流与链接。

麦克风、设备监听端口、虚拟节点、当前进程和身份不明的流均不符合条件。出现未授权连接会停止采集。该功能会包含其他应用主动播放的声音，包括通知和其他应用主动监听的麦克风声音。它无法从已混合的应用输出中分离某个声音。

## 画面

共享前用测试图验证编码链路。共享走桌面门户授予的 PipeWire 文件描述符与节点。需要支持 keepalive-time 的 pipewiresrc、videorate、h264parse 和可用的 VA、CUDA/NVENC 或 OpenH264 插件。自动尝试显卡路径，支持时协商 DMA-BUF。驱动和桌面环境可能改用共享内存，不能保证全部设备零拷贝。

摄像头优先使用 v4l2src 并按需解码 MJPEG。若插件不可用，同一设备可回退至 V4L2 直接采集，交给 GoMeet 通用编码器。直接采集路径会在系统内存中转换图像。两种路径只打开指定的 /dev/videoN。

编码完成后，appsink 将单个 H.264 访问单元交给 Go。原始帧可在编码前丢弃以限制积压。支持播放中更改码率的插件还会处理即时关键帧请求。分辨率变化仍可能重建管线，复用已获授权的桌面会话。

缺少原生组件时可回退到原有兼容路径。设置 `GOMEET_MEDIA=cli` 可排查原生组件问题。已拒绝的门户请求不会重新弹出，音频过滤失败也不会改录整个扬声器。

## 复测

以下音频测试启动私有 PipeWire 服务，合成应用声音，检查排除自身、应用切换、关闭时清理链接。测试夹具需要 PipeWire 命令行工具，第二轮另需 WirePlumber、PipeWire-Pulse 和 pacat。视频测试把命令搜索路径设为空目录，使用 GStreamer 测试图验证运行时控制。测试不会打开摄像头和真实桌面。

```sh
./scripts/build-pipewire.sh
CGO_ENABLED=0 go test -c -o dist/loopback.test ./internal/loopback
CGO_ENABLED=0 go test -c -o dist/vcodec.test ./internal/vcodec
for pulse in 0 1; do
  GOMEET_TEST_PIPEWIRE=1 GOMEET_TEST_NATIVE_PIPEWIRE=1 GOMEET_TEST_PULSE=$pulse \
    ./dist/loopback.test -test.v -test.run '^TestIsolatedPipeWire$'
done
GOMEET_TEST_GSTREAMER=1 ./dist/vcodec.test -test.v -test.run '^TestNativeGstControls$'
```
