/**
 * Jetson Hub Client & Local Collector State
 *
 * 职责：
 * 1. 管理当前 Chrome Profile 对应的采集节点配置（全部仅存本机 `chrome.storage.local`，
 *    确保多 Profile 各自独立，不会互相覆盖节点名与密钥）。
 * 2. 封装 Jetson 总端协议：
 *    - GET  /health
 *    - GET  /api/commands/poll
 *    - POST /api/report
 *    - POST /api/commands/ack
 * 3. 保存本节点最近一次采集结果与诊断日志，供弹窗直观展示。
 */

const HUB_CONFIG_KEY = 'gemini_usage_hub_config_v1';
const LAST_RUN_KEY = 'gemini_usage_last_run_v1';

export const DEFAULT_HUB_CONFIG = Object.freeze({
  enabled: false,
  hubUrl: '',
  token: '',
  nodeId: '',
  nodeLabel: '',
  accountEmail: '',
  accountLabel: '',
  tier: 'ai_pro',
  intervalHours: 6, // 默认每 6 小时查一次，仅在活跃时段内自动执行
  activeStartHour: 8, // 早上 08:00 开始
  activeEndHour: 22,  // 晚上 22:00 停止（夜间不自动拉取）
  // 架构分工：Antigravity 编程额度由本机 WSL 受控 agy 实例采集，Chrome 扩展默认仅采集 Flow / Google One 视频积分。
  // 仅当用户显式开启 captureAntigravityWeb 时，后台巡检才会访问 antigravity.google.com。
  captureAntigravityWeb: false,
  targetUrls: [
    'https://labs.google/fx/tools/flow',
    'https://one.google.com/ai/activity',
  ],
});

function isExt() {
  return typeof chrome !== 'undefined' && Boolean(chrome?.storage?.local);
}

export function normalizeHubConfig(raw) {
  const src = raw && typeof raw === 'object' ? raw : {};
  const nodeId = String(src.nodeId || '').trim() || `pc_${Math.random().toString(36).slice(2, 8)}`;
  const urls = Array.isArray(src.targetUrls)
    ? src.targetUrls.map((u) => String(u || '').trim()).filter((u) => /^https?:\/\//i.test(u))
    : [...DEFAULT_HUB_CONFIG.targetUrls];
  const hours = Number(src.intervalHours);
  const startH = Number(src.activeStartHour);
  const endH = Number(src.activeEndHour);
  return {
    enabled: Boolean(src.enabled),
    hubUrl: String(src.hubUrl || '').trim().replace(/\/+$/, ''),
    token: String(src.token || '').trim(),
    nodeId,
    nodeLabel: String(src.nodeLabel || '').trim() || nodeId,
    accountEmail: String(src.accountEmail || '').trim().toLowerCase(),
    accountLabel: String(src.accountLabel || '').trim(),
    tier: ['ai_pro', 'ai_ultra', 'free'].includes(src.tier) ? src.tier : 'ai_pro',
    intervalHours: Number.isFinite(hours) && hours >= 1 && hours <= 24 ? hours : 6,
    activeStartHour: Number.isInteger(startH) && startH >= 0 && startH <= 23 ? startH : 8,
    activeEndHour: Number.isInteger(endH) && endH >= 1 && endH <= 24 ? endH : 22,
    captureAntigravityWeb: Boolean(src.captureAntigravityWeb),
    targetUrls: urls.length > 0 ? urls : [...DEFAULT_HUB_CONFIG.targetUrls],
  };
}

/**
 * 解析后台巡检实际访问的目标页列表。
 * 当 captureAntigravityWeb 为 false（默认）时，自动过滤旧配置中残留的 antigravity.google* 地址，
 * 避免与本机 WSL agy 实例冲突或产生无意义的后台弹窗抓取失败。
 */
export function resolveSweepUrls(cfg) {
  const raw = Array.isArray(cfg?.targetUrls) && cfg.targetUrls.length > 0
    ? cfg.targetUrls
    : DEFAULT_HUB_CONFIG.targetUrls;
  if (cfg?.captureAntigravityWeb) {
    return [...raw];
  }
  const filtered = raw.filter((u) => !/^https?:\/\/[^/]*antigravity\.google/i.test(String(u || '')));
  return filtered.length > 0 ? filtered : [...DEFAULT_HUB_CONFIG.targetUrls];
}

/**
 * 判断指定本地时刻是否处于自动采集活跃时段 [activeStartHour, activeEndHour) 内。
 * 约定：start == end 视为全天允许；start < end（如 8..22）表示 08:00:00 至 21:59:59。
 */
export function isWithinActiveWindow(cfg, now = new Date()) {
  const start = Number.isInteger(cfg?.activeStartHour) ? cfg.activeStartHour : 8;
  const end = Number.isInteger(cfg?.activeEndHour) ? cfg.activeEndHour : 22;
  if (start === end) return true;
  const h = now.getHours();
  if (start < end) return h >= start && h < end;
  return h >= start || h < end;
}

/**
 * 计算下一次自动采集时刻：
 * - 若当前处于夜间静默时段，直接对齐到下一个 activeStartHour:00（如次日 08:00）；
 * - 若当前处于活跃时段，按 now + intervalHours 推算；若落入静默时段，则顺延至下一个 activeStartHour:00。
 */
export function computeNextScheduledRun(cfg, now = new Date()) {
  const intervalMs = Math.max(1, Number(cfg?.intervalHours) || 6) * 3600 * 1000;
  const start = Number.isInteger(cfg?.activeStartHour) ? cfg.activeStartHour : 8;
  const end = Number.isInteger(cfg?.activeEndHour) ? cfg.activeEndHour : 22;

  const nextStartAfter = (ref) => {
    const t = new Date(ref.getTime());
    t.setHours(start, 0, 0, 0);
    if (t.getTime() <= ref.getTime()) {
      t.setDate(t.getDate() + 1);
    }
    return t;
  };

  if (!isWithinActiveWindow({ activeStartHour: start, activeEndHour: end }, now)) {
    return nextStartAfter(now);
  }

  const candidate = new Date(now.getTime() + intervalMs);
  if (isWithinActiveWindow({ activeStartHour: start, activeEndHour: end }, candidate)) {
    return candidate;
  }
  return nextStartAfter(candidate);
}

export async function loadHubConfig() {
  let raw = null;
  if (isExt()) {
    const res = await chrome.storage.local.get(HUB_CONFIG_KEY);
    raw = res?.[HUB_CONFIG_KEY] || null;
  }
  return normalizeHubConfig(raw);
}

export async function saveHubConfig(cfg) {
  const normalized = normalizeHubConfig(cfg);
  if (isExt()) {
    await chrome.storage.local.set({ [HUB_CONFIG_KEY]: normalized });
  }
  return normalized;
}

export async function loadLastRun() {
  if (!isExt()) return null;
  const res = await chrome.storage.local.get(LAST_RUN_KEY);
  return res?.[LAST_RUN_KEY] || null;
}

export async function saveLastRun(run) {
  if (!isExt()) return run;
  await chrome.storage.local.set({ [LAST_RUN_KEY]: run });
  return run;
}

function buildHeaders(cfg, hasBody = false) {
  const headers = {};
  if (cfg.token) headers['X-Hub-Token'] = cfg.token;
  if (hasBody) headers['Content-Type'] = 'application/json';
  return headers;
}

export async function checkHubHealth(cfg) {
  if (!cfg.hubUrl) throw new Error('请先填写 Jetson 总端地址');
  const res = await fetch(`${cfg.hubUrl}/health`, {
    method: 'GET',
    headers: buildHeaders(cfg, false),
  });
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  return res.json();
}

export function buildEventStreamRequest(cfg) {
  if (!cfg.enabled || !cfg.hubUrl) return null;
  const qs = new URLSearchParams({
    nodeId: cfg.nodeId,
    label: cfg.nodeLabel,
    collectorType: 'chrome_extension',
    email: cfg.accountEmail || '',
  });
  return {
    url: `${cfg.hubUrl}/api/events/stream?${qs.toString()}`,
    headers: {
      ...buildHeaders(cfg, false),
      Accept: 'text/event-stream',
    },
  };
}

export async function pollHubCommand(cfg) {
  if (!cfg.enabled || !cfg.hubUrl) return null;
  const qs = new URLSearchParams({
    nodeId: cfg.nodeId,
    label: cfg.nodeLabel,
    collectorType: 'chrome_extension',
    email: cfg.accountEmail || '',
  });
  const res = await fetch(`${cfg.hubUrl}/api/commands/poll?${qs.toString()}`, {
    method: 'GET',
    headers: buildHeaders(cfg, false),
  });
  if (!res.ok) throw new Error(`poll HTTP ${res.status}`);
  const data = await res.json();
  return data?.command || null;
}

export async function postHubReport(cfg, reportBody) {
  if (!cfg.hubUrl) throw new Error('未配置 Jetson 总端地址');
  const res = await fetch(`${cfg.hubUrl}/api/report`, {
    method: 'POST',
    headers: buildHeaders(cfg, true),
    body: JSON.stringify(reportBody),
  });
  if (!res.ok) {
    const errText = await res.text();
    throw new Error(`report HTTP ${res.status}: ${errText.slice(0, 120)}`);
  }
  return res.json();
}

export async function ackHubCommand(cfg, commandId, status, message) {
  if (!cfg.hubUrl || !commandId) return;
  await fetch(`${cfg.hubUrl}/api/commands/ack`, {
    method: 'POST',
    headers: buildHeaders(cfg, true),
    body: JSON.stringify({
      commandId,
      nodeId: cfg.nodeId,
      status,
      message,
    }),
  });
}
