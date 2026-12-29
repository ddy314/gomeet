# GoMeet

GoMeet 是一款供朋友一起开语音会议的桌面应用，支持 Windows 和 Linux。每场会议最多 6 人，无需注册。所有成员使用同一台服务器，只要分享 9 位会议号就能入会。

![GoMeet 首页](docs/home.png)

## 开始通话

1. 双方打开配置好同一台服务器的新版 GoMeet。旧版的邀请链接和会议号无法使用。
2. 发起人填写昵称，点击 **新建会议**，再点 **复制会议号**。屏幕上每 3 位一组，复制出来是连续的 9 位数字。
3. 朋友输入或粘贴会议号，点击 **加入会议**。
4. 默认静音入会。点击 **打开麦克风** 或按 **Ctrl+M** 说话。绿色边框表示正在说话。

发起人离开后，其他人可以继续通话。最后一人离开时，服务器关闭房间，会议号随即失效。

## 音频与设置

点击麦克风旁的 **⌃**，分别选择扬声器和麦克风。勾选项是当前设备，选择保存在本机。插拔耳机后，可以打开 **音频设置 → 刷新设备**。当前版本建议佩戴耳机以减少回声。

![通话中的设备菜单](docs/call-devices.png)

- **静音** 释放麦克风，仍能听到其他人。
- **停用电脑音频** 关闭收音和播放，保留会议连接。重新启用后需要手动开麦。
- 点击右上角齿轮，在 **常规** 里设置入会时静音、是否显示会议时长和离开前确认。

## 自行部署

桌面端使用 [MyGo](https://github.com/egoist/mygo) 绘制界面，以 [Pion WebRTC](https://github.com/pion/webrtc) 传输 Opus 语音。GoMeet 服务器在内存中管理房间，转发信令和加密语音包。客户端优先通过 QUIC 连接，入会时 UDP 不可用会尝试同一端口的 TCP/TLS。无需 Tailscale、Cloudflare Worker 或公共 STUN 服务。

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

将 `client.json` 通过安全渠道传到构建机。**服务器私钥所在的 `server.json` 只保留在服务器上。** 客户端配置包含服务器地址、用于验证服务器的证书和共享访问密钥。持有配置或内置配置的客户端即可建会，知道会议号即可加入对应会议。请只与受信任的人分享。

### 桌面端

在 Linux 构建机的项目根目录执行以下命令。生成的 `dist/gomeet` 和 `dist/GoMeet.exe` 分别适用于 Linux x64 和 Windows x64，已内置客户端配置，可以单独发给朋友。

```sh
./scripts/build.sh /path/to/client.json
```

Linux 运行时需要 GTK 4、PulseAudio 或带 PulseAudio 兼容服务的 PipeWire，以及中文字体。Windows 使用 WASAPI。

公开构建不含任何私人服务器配置。使用 [GitHub Actions](https://github.com/ddy314/gomeet/actions/workflows/check.yml) 的通用版本时，将 `client.json` 放在可执行文件旁边。开发时可直接运行 `GOMEET_PROFILE=/path/to/client.json go run .`。

## 测试

本地测试使用回环服务器和合成音频，覆盖建会、复制会议号、多人通话、设备切换、房间隔离和 TCP 回退。

```sh
go vet ./...
go test ./...
go test -race ./...
```

以下可选测试会连接指定的服务器，创建临时房间，验证双向语音、长时间静音后的恢复和会议号失效。测试使用合成音频，无需打开真实麦克风。

```sh
GOMEET_LIVE_PROFILE=/path/to/client.json go test -run '^TestLive' -timeout 120s -count=1 -v ./internal/meeting
```
