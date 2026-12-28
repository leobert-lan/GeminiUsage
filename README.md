# GeminiUsage · 多账号 Google AI 额度总端与 QQ 控制台

面向拥有多个 Google AI One 账号的轻量个人额度查账与调度工具。采用**本机单二进制 Go 总端 + 本地无头 WSL2（官方 `agy` CLI）+ 本机瞬时无头 Chrome CDP（Google Flow 积分）+ QQ 官方单聊控制台**的极简架构，零第三方依赖、零浏览器扩展、零常驻多窗口。

> **历史归档提示**：旧版 Chrome 扩展已软归档至 [archive/extension/](file:///c:/Users/Lenovo/Downloads/test/GeminiUsage/archive/README.md)，不参与构建与运行，日常开发与 AI 排查请直接忽略 `archive/` 目录。

## 系统架构（零扩展 · 零常驻浏览器）

```text
[手机 QQ 单聊（底部常驻菜单 + Markdown 额度卡片 + 快捷按钮）]
        ▲
        │ 腾讯官方 WSS 长连接 + API v2（免公网 IP / 免域名 / 免小号）
        ▼
[本机 Go 总端 · 127.0.0.1:8787（单文件静态二进制，零外部依赖）]
  ├── internal/wslagy  # 直驱本地无头 WSL2 (GeminiAgyWSL) 多账号官方 agy usage --json
  ├── internal/flowcdp # 按需瞬时拉起本机 Chrome 独立目录经 CDP 读 Flow 积分（5 秒即退）
  ├── internal/qqbot   # OAuth2 换票 + RFC 6455 WSS + Markdown/按钮降级 + 底部菜单
  ├── internal/server  # 并发刷新 + ChatOps + 嵌入式设置页
  ├── internal/advisor # 双限额数学推荐引擎（5H 短窗 + 周池余量 + AI 点数清零紧迫度）
  └── internal/store   # 并发安全原子落盘 hub-state.json
        ├──▶ [本地无头 WSL2: GeminiAgyWSL]           # 独立 HOME 隔离多账号 OAuth，专采 Antigravity 编程双额度
        └──▶ [本机瞬时 Chrome CDP (flow-profiles/)]  # 零扩展、零常驻，低频按需采集 Flow 视频积分
```

## 仓库目录结构

```text
GeminiUsage/
├── hub/                        # Go 总端（纯标准库，零外部依赖）
│   ├── main.go                 # 入口（QQBot 网关 + WSL 采集 + Flow 采集监督协程）
│   ├── internal/
│   │   ├── model/              # 领域契约与设置结构（WSL / Flow / QQBot）
│   │   ├── wslagy/             # 无头 Debian WSL2 官方 agy CLI 并发调度与 JSON 解析
│   │   ├── flowcdp/            # 零依赖 RFC 6455 CDP 客户端与 Flow 视频积分解析器
│   │   ├── advisor/            # 5H 短窗 + 周池 + AI 点数数学推荐引擎
│   │   ├── store/              # 并发安全原子落盘 JSON 存储
│   │   ├── sentinel/           # 全员重置舆情监控（默认关闭）
│   │   ├── qqbot/              # 零依赖 QQ 官方机器人 API v2（WSS / Markdown / 按钮 / 菜单）
│   │   ├── notify/             # QQ 官方机器人 / Bark / ntfy / Webhook 推送网关
│   │   └── server/             # 本地 HTTP + ChatOps + 嵌入式管理页
│   └── scripts/
│       ├── build-jetson.ps1    # 离线静态编译 Windows AMD64 与 Linux ARM64
│       ├── service-windows.ps1 # Windows 无黑框开机自启与日志滚存管理
│       ├── wsl-agy.ps1         # WSL2 多账号官方 agy 授权与状态排查脚本
│       └── flow-browser.ps1    # 本机独立 Chrome Flow 登录目录初始化与测试脚本
├── archive/                    # 已退场的旧版 Chrome 扩展软归档（默认忽略）
└── doc/design/                 # 历史设计文档
```

## 一、编译与启动本机总端（Windows）

1. 编译二进制（产物输出至 `hub/dist/`，已被 `.gitignore` 忽略）：
   ```powershell
   .\hub\scripts\build-jetson.ps1
   ```
2. 注册并启动后台无黑框服务：
   ```powershell
   .\hub\scripts\service-windows.ps1 install
   .\hub\scripts\service-windows.ps1 status
   ```
3. 浏览器打开 `http://127.0.0.1:8787`，点右上角齿轮完成 WSL 账号列表与 QQ 官方机器人配置。

## 二、初始化多账号采集（零常驻浏览器）

### 1. Antigravity 编程双额度（本地 WSL2 `GeminiAgyWSL`）

为每个账号执行一次官方无浏览器 OAuth 登录，凭证自动隔离落盘在 `/var/lib/agy-profiles/<id>/.gemini/`：

```powershell
.\hub\scripts\wsl-agy.ps1 login leo
.\hub\scripts\wsl-agy.ps1 login bob
.\hub\scripts\wsl-agy.ps1 login evan
.\hub\scripts\wsl-agy.ps1 status
```

### 2. Google Flow 视频积分（本机瞬时无头 Chrome CDP）

为需要自动同步 Flow 积分的账号执行一次独立窗口登录（不触碰日常 Chrome Profile，看到积分后关闭窗口即可）：

```powershell
.\hub\scripts\flow-browser.ps1 login leo
.\hub\scripts\flow-browser.ps1 login bob
.\hub\scripts\flow-browser.ps1 login evan
.\hub\scripts\flow-browser.ps1 status
```

完成后日常无需打开任何 Chrome 窗口，在手机 QQ 发送 **`额度`** / **`刷新`** / **`节点`** 或在 `http://127.0.0.1:8787` 点击 **刷新余额** 即可。

## 三、测试验证

```powershell
cd hub; go test -v -race ./...
```
