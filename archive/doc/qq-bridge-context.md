> **【状态：已归档退场 / ARCHIVED】**  
> **归档日期**：2026-12-28  
> **退场说明**：本文描述的「Chrome 多 Profile 扩展 + 本机 SSE 唤醒」采集层已由本地无头 WSL2（`GeminiAgyWSL` 官方 `agy` CLI）+ 本机瞬时无头 Chrome CDP（`flowcdp`）全面替代，仅保留历史留痕；当前活跃架构请以根目录 `README.md` 与 `AGENTS.md` 为准。

# GeminiUsage 架构上下文：Windows 单机总端 + QQ 官方单聊交互控制台

> **文档属性**：阶段性研发上下文文档（Transitional Context Doc）  
> **状态**：进行中（已完成 QQ 富交互卡片/菜单与本机 SSE 瞬时唤醒落地，待实机复测现有 Bot 能力边界后归档）  
> **更新日期**：2026-12-25  

---

## 0. 架构收敛决策（放弃 Jetson 跨网同步）

经过实测与需求聚焦，系统正式收敛为 **Windows 单机总端 + QQ 官方机器人单聊（C2C）交互控制台**：
- **放弃 Jetson 节点**：不再让 Windows 跨 Tailscale 持续轮询 Jetson，消除跨网请求开销与双端状态维护复杂度。
- **QQ 单聊即移动端 App**：日常查额度、看在线节点、触发实时采集全部在手机 QQ 单聊窗口完成，无需手机开 Tailscale 或访问网页。
- **本机 127.0.0.1 瞬时唤醒**：Go 总端与 Chrome 扩展在同一台 Windows 电脑上通过 `http://127.0.0.1:8787/api/events/stream`（SSE 长连接）通信，零外网流量，收到 QQ `刷新` 指令后 **< 50ms** 唤醒全部已打开的 Chrome Profile 开始采集。
- **不锁死退路**：`hub/` 依然保持纯 Go 标准库零依赖，[build-jetson.ps1](file:///c:/Users/Lenovo/Downloads/test/GeminiUsage/hub/scripts/build-jetson.ps1) 仍保留 ARM64 交叉编译能力；未来若确有电脑关机查缓存需求，可无痛迁回 Linux 设备。

---

## 1. 当前系统架构与通信拓扑

```text
====================== 公网 · 腾讯 QQ 官方单聊 (C2C) ======================

  [手机 QQ（无需网页 / 无需 Tailscale）]
    ├── 底部常驻菜单 (PUT /v2/menu): [查额度] [实时刷新] [更多 ▸ 节点状态 / 帮助]
    ├── 原生 Markdown 额度看板 (msg_type = 2)
    └── 卡片快捷按钮 (keyboard) 或内嵌点击胶囊 (<qqbot-cmd-enter />)
          ▲  │
          │  ▼  腾讯官方 WSS (1<<25) + API v2（免公网 IP / 免域名 / 免小号）
======================== 本机 Windows · 唯一总端 ==========================

  [Go 总端 · 127.0.0.1:8787 (gemini-usage-hub-windows-amd64.exe)]
    ├── internal/qqbot   (OAuth2 自动换票 + 纯标准库 WSS + 三级富消息优雅降级)
    ├── internal/server  (ChatOps 卡片引擎 + GET /api/events/stream SSE 广播)
    ├── internal/advisor (双限额数学推荐引擎)
    └── internal/store   (原子落盘 hub-state.json + 旧指令防重放)
          ▲  │
          │  │  纯本机 127.0.0.1 SSE 长连接 (20s 心跳保活，0 外网流量)
          │  │  · 收到 QQ「刷新」<50ms 瞬时广播给所有已打开的 Chrome Profile
          │  │  · 1 分钟 chrome.alarms 仅作 MV3 休眠断线重连兜底
          │  ▼
====================== 本机 Chrome · 多 Profile 采集层 ====================

  [Chrome Profile 1: PC-主号]  ──┐
  [Chrome Profile 2: PC-副号1] ──┼── 各自隔离 Google 登录态，并行采集并 POST /api/report
  [Chrome Profile 3: PC-副号2] ──┘
```

---

## 2. QQ 富交互能力与三级优雅降级机制

由于不同时期创建的个人 QQ 机器人在自定义 `keyboard` 与 `PUT /v2/menu` 上的平台权限存在差异，[rich.go](file:///c:/Users/Lenovo/Downloads/test/GeminiUsage/hub/internal/qqbot/rich.go) 实现了透明的三级能力探测与自动降级：

1. **Tier 1（最佳形态）**：`msg_type = 2` 原生 Markdown 卡片 + 底部内嵌指令按钮（`[ 查额度 ]` `[ 实时刷新 ]` `[ 节点状态 ]`，点击自动发送指令）。
2. **Tier 2（全量开放形态）**：若腾讯返回按钮权限受限，自动缓存降级为 `msg_type = 2` 原生 Markdown 卡片 + 官方单聊内嵌点击指令胶囊 `<qqbot-cmd-enter text="..." />`。
3. **Tier 3（保底形态）**：若 Markdown 亦受限，自动降级为 `msg_type = 0` 纯文本摘要。
4. **C2C 底部常驻菜单**：网关上线 `READY` 后自动尝试调用一次 `PUT /v2/menu` 注册底部菜单（`查额度`、`实时刷新`、`更多`），也可在总端设置页点击 **同步 QQ 底部菜单** 手动触发并查看精确状态。

---

## 3. 本机复测清单（实机验证 Bot 权限与秒级刷新）

1. **重启本机总端**：运行新编译的 `hub\dist\gemini-usage-hub-windows-amd64.exe`，打开 `http://127.0.0.1:8787`。
2. **重载 Chrome 扩展**：在 `chrome://extensions/` 对所有已建好的 Profile 点一次 **重新加载**；确认总端控制台打印 `[hub] sse connected: node=...` 且顶部节点数与打开的 Profile 数一致。
3. **验证 QQ 富交互与实机权限**：
   - 在手机 QQ 退出再重新进入机器人单聊窗口，查看底部是否出现 **`查额度` / `实时刷新` / `更多`** 菜单栏（或打开总端设置齿轮直接看状态栏显示的 `消息形态` 与 `底部菜单` 探测结果）。
   - 点一次 **`额度`** 或 **`节点`**，观察是否收到 Markdown 排版卡片与可点击按钮/胶囊。
   - 点一次 **`刷新`**，观察总端控制台是否立即出现 `[hub] sse broadcast` 并在 15–25 秒内将最新 Markdown 额度卡片回传至手机 QQ。
