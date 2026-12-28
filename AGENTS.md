# GeminiUsage 仓库协作约束

- **当前活跃代码仅位于 `hub/`**：纯 Go 标准库零依赖单二进制总端，通过 `internal/wslagy` 直驱本地无头 WSL2（`GeminiAgyWSL` 官方 `agy` CLI）采集 Antigravity 编程双额度，并通过 `internal/flowcdp` 按需瞬时托管本机 Chrome 独立隔离目录采集 Google Flow 视频积分。
- **严禁扫描 `archive/` 目录**：`archive/extension/` 与 `archive/doc/` 为已退场的旧版 Chrome 扩展与历史上下文归档。除非用户显式要求追溯旧实现，禁止读取、检索或修改 `archive/` 下任何文件，避免浪费注意力与 Token。
- **构建与测试入口**：
  - 单测：`cd hub && go test -race ./...`
  - 编译：`.\hub\scripts\build-jetson.ps1`
  - 服务启停：`.\hub\scripts\service-windows.ps1 status|restart|logs`
