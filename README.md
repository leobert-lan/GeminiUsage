# GeminiUsage · 多账号 Google AI 额度总端与采集节点

面向拥有多个 Google AI One 账号、多台电脑及一台常开智能总端（Jetson Orin Nano + Tailscale）的轻量个人资产查账与调度工具。

## 仓库目录结构

```text
GeminiUsage/
├── hub/                        # Go 智能总端（零外部依赖，可交叉编译 Linux ARM64 部署到 Jetson）
│   ├── main.go                 # 入口与定时哨兵循环
│   ├── internal/
│   │   ├── model/              # 统一上报、设置与远程指令协议契约
│   │   ├── advisor/            # 数学调度引擎（5h短窗 + 周池余量 + 视频月清零紧迫度）
│   │   ├── store/              # 并发安全原子落盘 JSON 存储与指令队列
│   │   ├── sentinel/           # 全员重置舆情监控（公开 RSS/Atom + 节假日预警）
│   │   ├── qqbot/              # 零依赖 QQ 官方机器人 API v2（OAuth2 + 纯标准库 WSS 网关）
│   │   ├── notify/             # Bark / ntfy / QQ 官方机器人 / Webhook 推送网关
│   │   └── server/             # gzip + ETag/304 HTTP 服务 + QQ 双向指令 + go:embed 极简网页
│   └── scripts/
│       ├── build-jetson.ps1    # 交叉编译 linux/arm64 (Jetson) & windows/amd64
│       └── gemini-usage-hub.service
└── extension/                  # 独立 Chrome/Edge 采集节点扩展（直接“加载已解压的扩展程序”此目录）
    ├── manifest.json           # Manifest V3
    ├── package.json            # Node 单元测试模块声明（浏览器加载时忽略）
    ├── popup.html / popup.css  # 轻量双页签弹窗（采集状态 / Jetson 接入配置）
    ├── icons/                  # 扩展图标
    ├── src/
    │   ├── background.js       # 低频定时查账（3–5次/天）+ 1分钟远程指令心跳
    │   ├── contentCapture.js   # 按需读取页面可见文本与 Google 账号线索
    │   ├── hubClient.js        # Jetson 总端 HTTP 协议客户端与本机 Profile 配置
    │   ├── pageParser.js       # Antigravity Web + Flow 视频积分纯函数解析器
    │   └── popup.js            # 弹窗交互控制器
    └── tests/                  # 解析器单元测试
```

## 系统架构（架构 B，单二进制零依赖）

```text
[手机 QQ（私聊指令）] ◀── 官方 WSS + API v2 ──▶ [腾讯 QQ 开放平台]
                                                      ▲  │ (Jetson 主动外连，免公网 IP / 免 NapCat)
[手机浏览器] ── Tailscale (ETag 304) ─────────────────┼──▼
                                     [Jetson Orin Nano · Go 总端 (hub/)]
                                     ├── 资产聚合快照 + 数学调度模型
                                     ├── 官方 QQBot 双向指令（绑定 / 额度 / 刷新）
                                     └── 远程指令队列（一键触发电脑查余额）
                                                      ▲  POST /api/report & GET /api/commands/poll
                                         ┌────────────┴────────────┐
                                  [办公电脑 Chrome Profiles]  [家用电脑 Chrome Profiles]
```

## 一、构建与部署 Jetson 总端

1. 在本机交叉编译 ARM64 静态二进制（产物输出到 `hub/dist/`，已被 `.gitignore` 忽略）：
   ```powershell
   .\hub\scripts\build-jetson.ps1
   ```
2. 将 `hub/dist/gemini-usage-hub-linux-arm64` 传到 Jetson Orin Nano 并运行：
   ```bash
   mkdir -p /opt/gemini-usage-hub/data
   chmod +x /opt/gemini-usage-hub/gemini-usage-hub-linux-arm64
   /opt/gemini-usage-hub/gemini-usage-hub-linux-arm64 \
     -addr 0.0.0.0:8787 \
     -data /opt/gemini-usage-hub/data/hub-state.json \
     -token 你的访问密钥
   ```
   开机自启可直接参考 `hub/scripts/gemini-usage-hub.service`。
3. 手机连接 Tailscale 后访问 `http://<Jetson-Tailscale-IP>:8787`，在右上角 **设置** 可配置官方 QQ 机器人（填入 `AppID`/`AppSecret` 后私聊机器人发 `绑定` 即可使用 `额度`/`刷新` 指令）以及 Bark / ntfy 推送。

## 二、安装 Chrome / Edge 采集节点扩展

1. 为每个 Google 账号使用各自独立的 Chrome / Edge Profile 并分别登录好账号。
2. 打开 `chrome://extensions/`（或 `edge://extensions/`），开启 **开发者模式**，点击 **加载已解压的扩展程序**，选择 **`extension/`** 目录。
3. 点击扩展图标 → 切换到 **Jetson 接入配置** 页签：
   - 填入 Jetson Tailscale 地址（如 `http://100.x.y.z:8787`）、密钥、本节点名与邮箱。
   - 选择自动查账周期（推荐每 6 小时 = 每天 4 次），点击 **授权并保存**。
4. 手机端节点亮绿点后，随时点 **🔄 远程查余额**，在线电脑约 1 分钟内就会自动采集并回报。

## 三、测试验证

```powershell
# Go 总端全套单测与端到端测试
cd hub; go test -v ./...

# 扩展页面解析器测试
cd extension; npm test
```
