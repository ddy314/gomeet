# GoMeet

GoMeet 是一款给朋友开语音会议用的桌面应用，支持 Windows 和 Linux，单个房间最多 6 人。输入昵称就能开会，无需注册。第一版专注语音，高分辨率、高帧率屏幕共享留待后续版本。

![GoMeet 入会界面](docs/home.png)

## 开始通话

1. 双方打开 GoMeet。发起人输入昵称，点 **新建会议**。
2. 点 **复制邀请**，把剪贴板里的完整邀请发给朋友。对方把它粘贴到 GoMeet 的输入框，点 **加入会议**。使用同一台在线信令服务器时，也可以只发 12 位会议号。
3. 默认静音入会。点击麦克风或按 **Ctrl+M** 开关麦克风。绿色边框表示正在说话。

公开构建默认使用局域网，发起人离开后会议结束。跨网络开会时，发起人可在右上角的设置里填入自己部署的 Worker 地址。收到完整邀请的人可以直接加入。

## 通过 Tailscale 开会

在两端都能入会但公网 UDP 直连失败时，可以用 Tailscale 单独建会。发起人的电脑负责房间和加密语音转发，发起人退出即散会。这种模式不访问 Worker 或公共 STUN。Tailscale 会根据网络条件选择直连或[中继](https://tailscale.com/docs/reference/device-connectivity)。

1. 双方先登录 Tailscale。确认朋友有权访问发起人的设备。不同账号可以使用[设备共享](https://tailscale.com/docs/features/sharing)。
2. 发起人使用 FlClash 时，在 FlClash 的 Tailscale 入站端口里加入 **TCP 47891**。[FlClash 内核](https://github.com/concord-net/concord/blob/main/docs/compatibility.md) 将这个端口转到本机回环地址。无需在路由器上开放公网端口。
3. 打开 **GoMeet → 设置 → Tailscale**，选择本机接入方式。发起人打开 **通过 Tailscale 新建会议**，填写本机 Tailscale IPv4 地址，保存后新建会议。也可以带 `--setup-tailscale` 参数打开设置。
4. 点 **复制邀请**。朋友把完整的 `gomeet-ts://` 邀请粘贴到 GoMeet 并加入。使用 FlClash 的朋友默认通过本机 SOCKS5 混合端口 7890 接入，可按实际设置调整。无需打开 TUN、填写发起人地址或启用建会开关。
5. 如果使用独立 Tailscale 应用，请在对应设备选择 **独立客户端**。发起人的 GoMeet 将直接监听该设备的 Tailscale IPv4 和 TCP 47891。

邀请包含房间编号和本次会议的 TLS 证书指纹。只向受信任的朋友发送邀请。Tailscale 模式需要双方都使用支持该功能的 GoMeet 版本。关闭建会开关即可恢复原来的建会方式。

Tailscale 通话默认先缓冲 40 毫秒。网络短暂停顿后，客户端会按顺序播放成批到达的语音，最多保留 28 帧（560 毫秒）。网络恢复稳定后，客户端会在安静时逐步缩短延迟。长时间断网仍可能造成停顿或丢字。播放缓冲在接收端生效，建议双方都更新。

## 音频设备

点击麦克风旁的 **⌃**，在入会前或通话中分别选择扬声器和麦克风。菜单会显示系统默认设备的名称，勾选项表示当前选择。设备选择保存在本机。插拔耳机后，重新打开菜单或在 **音频设置** 中刷新列表。

![通话中的设备菜单](docs/call-devices.png)

- **静音** 会释放麦克风，仍能听到其他人。
- **停用电脑音频** 会关闭收音和播放，保留会议连接。重新启用后需要手动开麦。
- 第一版没有声学回声消除，建议佩戴耳机。

## 设置

入会前或通话中点击右上角齿轮，打开统一的设置窗口。音频菜单中的 **音频设置** 直接进入音频栏，首页的 **在线会议** 或 **局域网** 直接进入网络栏。

| 栏目 | 可以调整的选项 |
| --- | --- |
| 常规 | 入会时静音、显示会议时长、离开会议前确认 |
| 音频 | 选择扬声器和麦克风、刷新设备列表 |
| 网络 | 设置信令服务器或局域网，选择系统默认、IPv4、IPv6 或双栈直连 |
| Tailscale | 设置建会地址、接入方式和 FlClash 混合端口 |

在线会议的直连选项仅调整语音和 STUN 的网络路径，房间信令沿用系统网络。选用物理网卡直连会尝试绕过代理，可能向参会者暴露真实公网地址。

切换栏目会保留未保存的选择。点击 **保存** 后，音频设备立即切换，入会和网络偏好在下次入会时生效。点击 **取消** 可放弃本次修改。

## 构建桌面端

安装 [go.mod](go.mod) 指定版本或更高版本的 Go。Linux 需要 GTK 4、PulseAudio 或带 PulseAudio 兼容服务的 PipeWire，以及中文字体。Windows 使用 WASAPI。

```sh
go run .
```

使用 POSIX Shell 运行 `./scripts/build.sh`，一次生成 Linux x64 的 `dist/gomeet` 和 Windows x64 的 `dist/GoMeet.exe`。也可以从 [GitHub Actions](https://github.com/ddy314/gomeet/actions/workflows/check.yml) 成功运行的构建中下载对应平台的压缩包。

## 部署在线信令

使用 Node.js 24 和有 Workers 权限的 Cloudflare 账号。在项目根目录执行以下命令。

```sh
cd worker
npm ci
npx wrangler login
npm run deploy
```

部署后，把输出的 HTTPS 地址填入 **设置 → 网络 → 信令服务器**。访问该地址的 `/health` 应返回 `{"ok":true}`。如需为朋友打包预设好服务器的客户端，可以在项目根目录运行以下命令，将示例域名替换为自己的地址。

```sh
GOMEET_SIGNAL=wss://meet.example.com ./scripts/build.sh
```

服务器地址会出现在客户端和邀请中。请勿在地址中放入密钥。在线服务允许持有邀请的人加入，尚无账号验证或等候室。请只向信任的人发送邀请，也只接受可信来源的邀请。

## 连接方式与测试

[MyGo](https://github.com/egoist/mygo) 绘制原生界面，[Pion WebRTC](https://github.com/pion/webrtc) 在成员之间传输 Opus 语音。在线模式使用 Cloudflare Workers 和 Durable Objects 管理房间、交换连接信息，音频不经过 Worker。公共 STUN 辅助建立直连，参与者可能看到彼此的网络地址。当前没有 TURN 中继，部分 NAT 或限制 UDP 的网络可能出现能入会却无法通话的情况。

```sh
go vet ./...
go test ./...
```

要连同本地 Worker 一起测试，可在一个终端运行 `npm run dev --prefix worker`，另一个终端在项目根目录运行以下命令。

```sh
GOMEET_TEST_WORKER=ws://127.0.0.1:8787 go test -race -count=1 ./...
```

测试使用合成音频校验双向通话、多人加入、静音和设备切换，不需要打开真实麦克风。Tailscale 测试在本机模拟 SOCKS5 和入站转发，需要本机回环 TCP 47891 空闲。
