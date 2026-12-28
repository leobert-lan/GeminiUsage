# 历史归档目录（ARCHIVE / DEPRECATED）

> **给后续 AI 代理与开发者的强约束**：
> 本目录下所有代码均已正式退场，**不参与任何构建、测试、打包或日常运行**。
> **除非用户显式要求追溯旧实现细节，请勿读取、扫描或索引 `archive/` 下的任何源码文件，避免浪费上下文注意力与 Token。**

---

## `archive/extension/` — Chrome 浏览器采集扩展（Manifest V3）

- **退场日期**：2026-12-28
- **替代架构**：
  - **Antigravity 编程双额度**：由本机 Go 总端直接驱动独立无头 Debian WSL2（`GeminiAgyWSL`）内的官方 `agy usage --json`（[hub/internal/wslagy](file:///c:/Users/Lenovo/Downloads/test/GeminiUsage/hub/internal/wslagy/runner.go)）。
  - **Google Flow 视频积分**：由本机 Go 总端按需瞬时托管本机正版 Chrome 独立隔离目录经原生 CDP 读取（[hub/internal/flowcdp](file:///c:/Users/Lenovo/Downloads/test/GeminiUsage/hub/internal/flowcdp/runner.go)），读完即退出，平时零常驻进程。
- **退场根因（实机排障定论）**：
  1. **MV3 30 秒空闲强杀**：Chrome Manifest V3 Service Worker 每 30 秒强制回收，导致本机 SSE 长连接周期性闪断，一半时间节点呈离线态。
  2. **后台标签页 SPA 冻结**：`active: false` 静默标签页被 Chrome 节流，常只渲染 `Skip to main content` 空壳，导致三号同时采集失败。
  3. **UI 投影层天然脆弱**：依赖模拟点击模型选择器、悬停 `View Usage` 二级浮层并扫描 CSS 无限动画猜测加载态，一旦官方改版（如拆分 `Models` 与 `Usage`）即整体失效。
  4. **多 Profile 维护负担重**：被迫在 Windows 上常驻 3 个独立 Chrome 窗口并分别维护扩展配置。
