# 发布 GoMeet 桌面版

[Check GoMeet](../.github/workflows/check.yml) 在推送到主仓库的 `main` 后运行。手动在该分支运行工作流也能发布。版本号为 `1.0.<工作流运行编号>`，两端的构建、更新清单和 Release 标签使用同一个编号。拉取请求只运行验证。

- 邀请页通过测试后，GitHub Pages 发布 `web/`。客户端默认复制 `https://ddy314.github.io/gomeet/join/#<会议号>`，网页只接受九位有效会议号，交给本机的 `gomeet://join/<会议号>`。
- Windows、Linux 和服务器测试均成功且邀请页已部署时，工作流从两端的构建产物中提取[允许发布的文件](../cmd/gomeet-release/main.go)。如果提交已被新的主分支提交取代，就跳过发布。仅修改 Go 测试、CI 工作流、首页说明、截图或本页时也会跳过自动发版，避免让用户为此重启。需要重新打包时可手动运行工作流。
- 用户首次下载 Windows ZIP 或 Linux tar.gz。自动更新读取最新正式版里的 `update-windows-amd64.json` 或 `update-linux-amd64.json`，两个平台的更新包均为 tar.gz。客户端通过 MyGo 校验 Ed25519 签名，签名覆盖应用标识、包类型、操作系统及架构、版本和完整压缩包的 SHA-256 摘要。更新时仅替换应用文件。
- 仅签名步骤使用 Actions 密钥 `GOMEET_UPDATE_KEY`。密钥为 Base64 编码的 64 字节 Ed25519 私钥，必须与 [update.pub](../scripts/update.pub) 对应。请单独备份私钥。更换公钥前须先用原密钥签发含新公钥的过渡版，并考虑尚未升级的客户端。切勿把私钥、`server.json`、`client.json` 或整个本机 `dist/` 作为发布附件。

## 本地验证

```sh
node --test scripts/test-invite-page.mjs
go vet . ./cmd/... ./internal/...
go test -race -timeout 150s . ./cmd/... ./internal/...
```

如需自行维护分发渠道，先修改工作流中的仓库和 Pages 设置、客户端的 `meeting.InviteBaseURL`、两个构建脚本的更新源、打包命令的下载地址和发布说明。使用独立的签名密钥及匹配的公钥。通过 `GOMEET_VERSION` 指定正式版版本号。未设置该变量时，构建脚本生成不自动更新的开发版。
