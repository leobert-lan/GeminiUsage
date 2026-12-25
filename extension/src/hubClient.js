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
  intervalHours: 6, // 默认每 6 小时查一次（约每天 4 次）
  targetUrls: [
    'https://antigravity.google.com',
    'https://flow.google',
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
    targetUrls: urls.length > 0 ? urls : [...DEFAULT_HUB_CONFIG.targetUrls],
  };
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
