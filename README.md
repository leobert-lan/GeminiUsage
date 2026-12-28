# GeminiUsage · 多账号 Google AI 额度总端与 QQ 控制台

面向拥有多个 Google AI One 账号的轻量个人额度查账与调度工具。采用**本机单二进制总端 + QQ 官方机器人单聊（C2C）交互控制台 + Chrome 多 Profile 采集扩展**的极简架构，零外部依赖、零跨网轮询、手机无需开网页即可随时查余额与触发实时刷新。

## 系统架构（Windows 单机 + 本地 WSL2 受控实例 + QQ 官方单聊）

```text
[手机 QQ 单聊（底部常驻菜单 + Markdown 额度卡片 + 快捷按钮）]
        ▲
        │ 腾讯官方 WSS 长连接 + API v2（免公网 IP / 免域名 / 免小号）
        ▼
[本机 Go 总端 · 127.0.0.1:8787（单文件静态二进制，零外部依赖）]
  ├── internal/wslagy  # 直驱本地无头 WSL2 (GeminiAgyWSL) 多账号官方 agy usage --json
  ├── internal/qqbot   # OAuth2 换票 + RFC 6455 WSS + Markdown/按钮降级 + 底部菜单
  ├── internal/server  # WSL 并发刷新 + SSE 唤醒 + ChatOps + 嵌入式设置页
  ├── internal/advisor # 双限额数学推荐引擎（5H 短窗 + 周池余量 + AI 点数清零紧迫度）
  └── internal/store   # 并发安全原子落盘 hub-state.json（CLI 权威来源保护）
        ├──▶ [本地无头 WSL2: GeminiAgyWSL]  # 独立 HOME 隔离多账号 OAuth，专采 Antigravity 编程双额度
        └──▶ [本机 Chrome 扩展 (可选低频)]   # 默认仅采集 Google Flow / Google One 视频积分，不阻塞 QQ 刷新
```

## 仓库目录结构

```text
GeminiUsage/
├── hub/                        # Go 总端（纯标准库，零外部依赖）
│   ├── main.go                 # 入口与官方 QQBot 网关监督协程
│   ├── internal/
│   │   ├── model/              # 上报、设置与远程指令协议契约
│   │   ├── advisor/            # 5H 短窗 + 周池 + AI 点数数学推荐引擎
│   │   ├── store/              # 并发安全原子落盘 JSON 存储与指令防重放
│   │   ├── sentinel/           # 全员重置舆情监控（默认关闭）
│   │   ├── qqbot/              # 零依赖 QQ 官方机器人 API v2（WSS / Markdown / 按钮 / C2C 菜单）
│   │   ├── notify/             # QQ 官方机器人 / Bark / ntfy / Webhook 推送网关
│   │   └── server/             # 本地 HTTP + SSE 实时唤醒 + QQ 双向指令 + 嵌入式管理页
│   └── scripts/
│       └── build-jetson.ps1    # 离线静态编译 Windows AMD64（并保留 Linux ARM64 交叉编译）
├── extension/                  # Chrome / Edge 采集扩展（加载已解压的扩展程序）
│   ├── manifest.json           # Manifest V3
│   ├── popup.html / popup.css  # 双页签弹窗（采集状态 / 总端接入配置）
│   ├── src/
│   │   ├── background.js       # 127.0.0.1 SSE 瞬时唤醒 + 日间定时采集 (08:00–22:00)
│   │   ├── contentCapture.js   # SPA 渲染等待 + Antigravity 多级弹窗自动读取
│   │   ├── hubClient.js        # 总端协议客户端与 Profile 隔离本地配置
│   │   ├── pageParser.js       # Antigravity 双限额 + Google One/Flow 中文 AI 点数解析器
│   │   └── popup.js            # 弹窗交互控制器
│   └── tests/                  # 解析器与调度单元测试
└── doc/design/                 # 架构上下文文档
```

## 一、编译与启动本机总端（Windows）

1. 执行编译脚本（产物输出至 `hub/dist/`，已被 `.gitignore` 忽略）：
   ```powershell
   .\hub\scripts\build-jetson.ps1
   ```
2. 启动本机总端：
   ```powershell
   cd hub\dist
   .\gemini-usage-hub-windows-amd64.exe
   ```
3. 浏览器打开 `http://127.0.0.1:8787`，点右上角齿轮 → **推送通知设置**：
   - 勾选 **启用 QQ 官方机器人**，填入 `AppID` 与 `AppSecret`（`绑定 OpenID` 留空），点 **保存设置**。
   - 重新打开齿轮确认状态变为 **`已连接 · 待绑定`**，可顺手点 **同步 QQ 底部菜单** 验证底部菜单权限。
4. 打开手机 QQ 私聊机器人，发送 **`绑定`** 完成主人绑定；之后即可直接点击底部菜单、卡片按钮或发送 **`额度`** / **`刷新`** / **`节点`** / **`帮助`**。

## 二、安装 Chrome 采集扩展（多账号建议独立 Profile）

1. 为每个 Google 账号新建独立的 Chrome Profile（右上角头像 → 添加 → 不登录同步），各自只登录 1 个 Google 账号。
2. 在每个 Profile 中打开 `chrome://extensions/` → 开启 **开发者模式** → **加载已解压的扩展程序** → 选择 **`extension/`** 目录。
3. 在扩展 **配置** 页签：
   - 接入开关：`开启`
   - 总端地址：`http://127.0.0.1:8787`
   - 节点名称：如 `PC-主号`、`PC-副号1`、`PC-副号2`
   - 点 **授权并保存**，扩展立即通过本机 SSE 接入总端，手机 QQ 发送 **`节点`** 或 **`刷新`** 即可秒级唤醒全部已打开的 Profile 采集并回传 Markdown 额度看板。

## 三、测试验证

```powershell
# Go 总端全套单测与竞态检测
cd hub; go test -v -race ./...

# 扩展解析器与活跃时段调度测试
cd extension; npm test
```
