# GeminiUsage 架构上下文：官方 QQ 机器人（API v2）、Jetson 部署与下阶段演进

> **文档属性**：阶段性研发上下文文档（Transitional Context Doc）  
> **状态**：进行中（官方 QQ 机器人 API v2 客户端与双向指令已落地，待实机核验既有 Bot 连通性及按需推进本机中继桥后归档）  
> **更新日期**：2026-12-25  

---

## 0. 核心架构变更与设计边界

本轮将 QQ 通道从原计划的 **OneBot v11 / NapCatQQ（挂 QQ 小号）** 正式切换为 **腾讯官方 QQ 机器人开放平台（API v2）**。

为避免引入 OpenClaw 重型运行时或 `botgo` 历史频道依赖树，总端采用**方案 B（纯 Go 标准库零依赖轻量实现）**，在 `hub/internal/qqbot/` 内仅实现业务必需的三个协议动作：
1. **OAuth2 自动换票**：`POST https://bots.qq.com/app/getAppAccessToken`（自动缓存与提前续期，识别 `HTTP 200` 业务错误与 `401` 重试）。
2. **官方 WebSocket 网关外连**：`GET /gateway` → 纯标准库 RFC 6455 TLS 长连接，仅订阅 `GROUP_AND_C2C_EVENT`（位掩码 `1 << 25`），支持心跳保活、断线自动 Resume/Identify 与设置页热重载。
3. **API v2 单聊 / 群聊纯文本收发**：`POST /v2/users/{user_openid}/messages` 与 `/v2/groups/{group_openid}/messages`（被动回复自动递增 `msg_seq` 防 `40054005` 去重；主动推送自动净化裸 URL 防官方文本拦截）。

刻意**不集成**的部分：不引入 OpenClaw 框架本体、不引入 `botgo` 第三方依赖、不实现频道/富媒体/Markdown 模板、不再在 Jetson 上部署 NapCatQQ Docker 容器，也不再需要 QQ 小号。

---

## 1. 更新后的系统架构与通信拓扑

系统按网络边界清晰划分为三层：**公网官方消息面**、**Tailscale 私网总端面**、**本机多 Profile 采集面**。

```text
=========================== 公网 · 腾讯官方平台 ===========================

  [手机 QQ（单聊 / 群@）]
          ▲  │
          │  ▼  (官方加密通信，无需 QQ 小号)
  [腾讯 QQ 开放平台]
    ├── OAuth2 换票: https://bots.qq.com/app/getAppAccessToken
    ├── 事件网关:    wss://api.sgroup.qq.com/websocket (Intents: 1<<25)
    └── 发信 API:    https://api.sgroup.qq.com/v2/users/{openid}/messages
          ▲  │
          │  │  ① Jetson 主动外连 WSS 长连接 + HTTPS 调 API
          │  │     (免公网 IP / 免域名 / 免 Webhook / 免 NapCat 容器)
          │  ▼
========================= Tailscale 私网 · 常开总端 =======================

  [手机浏览器] ── Tailscale HTTP (8KB gzip + ETag 304) ──▶ [Go 总端 · Jetson :8787]
                                                                ├── internal/qqbot   (零依赖 WSS + API v2)
                                                                ├── internal/server  (Web UI + ChatOps 指令引擎)
                                                                ├── internal/advisor (双额度数学推荐引擎)
                                                                └── internal/store   (原子落盘 hub-state.json)
                                                                      ▲  │
                         ② 当前模式: 1分钟 poll + 日间定时上报          │  │
                            (下阶段可选: -mode bridge 单条 SSE 零轮询)  │  ▼
=========================== 本机 · Chrome 采集层 ==========================

  [办公 / 家用电脑 Chrome 扩展 (Manifest V3 · 多 Profile 隔离登录态)]
    ├── 自动读取 antigravity.google.com (5H + 周池 + 分模型组)
    └── 自动读取 flow.google / AI 积分 (日间 08:00–22:00 定时 + 远程唤醒)
```

### 双向指令交互链路（QQ ChatOps）

```text
1. 首次绑定（无需手查 OpenID）
   手机 QQ 发「绑定」 ──WSS──▶ Go 总端原子写入 targetOpenId ──被动回复(seq=1)──▶ 绑定成功

2. 秒查缓存快照
   手机 QQ 发「额度」 ──WSS──▶ 读取内存快照与推荐引擎 ──被动回复(seq=1)──▶ 立即返回双额度摘要

3. 唤醒电脑实时采集
   手机 QQ 发「刷新」 ──WSS──▶ 下发 refresh_now 指令 ──被动回复(seq=1)──▶ 「已下发，等待回报…」
                                     │
                    (电脑扩展拉取并 POST /api/report)
                                     ▼
                              唤醒等待会话 ──被动回复(seq=2, 同一 msg_id)──▶ 返回最新额度汇总
```

---

## 2. 既有官方 QQ 机器人的核对与接入步骤

如果你复用的是之前已经创建好的 QQ 官方机器人（或在 [q.qq.com/qqbot/openclaw/index.html](https://q.qq.com/qqbot/openclaw/index.html) 创建的新机器人），接入前只需核对四项：

1. **获取凭证**：准备机器人的 **`AppID`** 与 **`AppSecret`**（注意 `AppSecret` 仅在创建或重置时明文展示一次）。
2. **核查管理后台（旧 Bot 建议确认）**：
   - 登录 [QQ 开放平台](https://q.qq.com/)，查看该机器人是否处于沙箱或已上线状态；若在沙箱中，确保你的测试 QQ 已加入沙箱白名单或单聊测试成员。
   - 核查 **开发设置 → IP 白名单**：若后台未开启/未配置白名单限制，家庭宽带动态 IP 可直接连线；若后台强校验白名单，总端设置页的实时状态栏会直接显示腾讯返回的错误码与提示，便于定位。
3. **在总端网页填写并热加载**：
   - 打开总端网页右上角齿轮 → **推送通知设置**。
   - 勾选 **启用 QQ 官方机器人（双向查额度 + 主动推送）**，填入 `AppID` 与 `AppSecret`，会话类型保持默认 **单聊 C2C（推荐）**，`绑定 OpenID` 保持留空，点 **保存设置**。
   - 无需重启总端；重新点开齿轮查看状态标签，应变为 **`已连接 · 待绑定`**（显示你的机器人名称）。
4. **手机 QQ 一键绑定与测试**：
   - 在手机 QQ 找到并打开该机器人的私聊窗口，发送 **`绑定`**。
   - 收到「绑定成功」回复后，总端即自动锁定你的 `user_openid`（此后其他人发消息会被静默忽略）。
   - 发送 **`额度`** 验证快照回复，发送 **`刷新`** 验证电脑节点联动，最后在网页设置中点 **发送测试推送** 验证主动推送通路。

---

## 3. 本机单机全链路实测（Windows）

在部署到 Jetson 前，可直接在本机完成「浏览器扩展 ↔ Go 总端 ↔ 官方 QQ 机器人」全链路闭环验证：

1. **编译并启动本机总端**：
   ```powershell
   .\hub\scripts\build-jetson.ps1
   cd C:\Users\Lenovo\Downloads\test\GeminiUsage\hub\dist
   .\gemini-usage-hub-windows-amd64.exe
   ```
   浏览器访问 `http://127.0.0.1:8787`。
2. **确认 Chrome 扩展采集正常**：
   - 在 `chrome://extensions/` 重新加载 `extension/`，扩展配置总端地址指向 `http://127.0.0.1:8787`。
   - 打开已登录的 `https://antigravity.google.com`，点击扩展 **采集当前页**，确认总端出现真实 5H / 周池额度。
3. **验证官方 QQ 机器人双向指令**：
   - 在 `http://127.0.0.1:8787` 设置页填入 `AppID` 与 `AppSecret` 并保存。
   - 手机 QQ 私聊机器人依次发送 **`绑定`** → **`额度`** → **`刷新`**，观察总端日志及手机 QQ 回复是否畅通。

---

## 4. Jetson Orin Nano 极简部署（Linux ARM64）

切换为官方 QQ 机器人后，Jetson 上**不再需要安装 Docker 或运行 NapCatQQ**，整套服务收敛为**唯一一个静态二进制文件**：

1. **上传产物**：将 `hub/dist/gemini-usage-hub-linux-arm64` 上传至 Jetson：
   ```bash
   sudo mkdir -p /opt/gemini-usage-hub/data
   sudo cp gemini-usage-hub-linux-arm64 /opt/gemini-usage-hub/
   sudo chmod +x /opt/gemini-usage-hub/gemini-usage-hub-linux-arm64
   ```
2. **配置 systemd 开机自启**（模板见 `hub/scripts/gemini-usage-hub.service`）：
   ```bash
   sudo cp gemini-usage-hub.service /etc/systemd/system/
   sudo systemctl daemon-reload
   sudo systemctl enable --now gemini-usage-hub
   sudo systemctl status gemini-usage-hub
   ```
3. **手机连 Tailscale 完成配置**：访问 `http://<Jetson-Tailscale-IP>:8787`，填入 QQ 机器人凭证并私聊发送 **`绑定`** 即可 24 小时在线。

---

## 5. 下阶段可选演进：本机静默中继桥（`-mode bridge`）

QQ 双向 ChatOps 已经落地。后续如果希望进一步消除电脑 Chrome 扩展每 1 分钟跨 Tailscale 轮询 Jetson，可按需补齐**阶段二：本机中继桥模式**：

- 复用同一 Go 二进制增加 `-mode bridge` 启动参数（监听 `127.0.0.1:8788`）。
- 电脑侧仅维持一条到 Jetson `/api/bridge/stream` 的 OS 级静默 SSE 长连接，零跨网轮询。
- 本机多个 Chrome Profile 统一连向 `127.0.0.1:8788`，收到 QQ `刷新` 指令后从原本最长 60 秒延迟缩短至秒级唤醒采集。
- 待 QQ 实机联调及中继桥收尾后，按文档治理规范更新 `README.md` 并将本文档归档。
