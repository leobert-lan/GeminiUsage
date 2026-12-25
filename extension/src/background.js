/**
 * Manifest V3 Thin Collector Service Worker (Architecture B)
 *
 * 职责边界非常单一：
 * 1. 按低频周期（默认每 6 小时 = 每天 4 次）在本 Profile 后台静默访问配置的目标页
 *    （antigravity.google.com + flow.google），提取额度并 `POST /api/report` 上报给 Jetson 总端。
 * 2. 每分钟向 Jetson 总端发一次 ~100 字节心跳（`GET /api/commands/poll`），
 *    收到手机端下发的 `refresh_now` 指令时立刻执行一次采集并回报。
 * 3. 不在扩展内做重复的本地看板与多账号调度——所有决策收敛在 Go 总端。
 */

import { parseGooglePageSnapshot } from './pageParser.js';
import {
  ackHubCommand,
  buildEventStreamRequest,
  computeNextScheduledRun,
  isWithinActiveWindow,
  loadHubConfig,
  pollHubCommand,
  postHubReport,
  saveLastRun,
} from './hubClient.js';

const ALARM_REFRESH = 'gemini-collector-scheduled-refresh';
const ALARM_HUB_POLL = 'gemini-collector-hub-poll';
const TAB_LOAD_TIMEOUT_MS = 20000;
const SPA_SETTLE_DELAY_MS = 3500;
const INTER_URL_DELAY_MS = 1200;

let isRunning = false;
let streamController = null;
let streamConnected = false;
let streamConnecting = false;
let streamReconnectTimer = null;
let streamBackoffMs = 3000;
let lastHandledCommandId = '';

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function waitForTabComplete(tabId, timeoutMs = TAB_LOAD_TIMEOUT_MS) {
  return new Promise((resolve) => {
    let settled = false;
    const finish = (timedOut) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      chrome.tabs.onUpdated.removeListener(onUpdated);
      chrome.tabs.onRemoved.removeListener(onRemoved);
      resolve({ timedOut });
    };
    const onUpdated = (updatedId, info) => {
      if (updatedId === tabId && info.status === 'complete') finish(false);
    };
    const onRemoved = (removedId) => {
      if (removedId === tabId) finish(true);
    };
    chrome.tabs.onUpdated.addListener(onUpdated);
    chrome.tabs.onRemoved.addListener(onRemoved);
    const timer = setTimeout(() => finish(true), timeoutMs);
  });
}

function isLoginOrChallengeUrl(url) {
  if (!url) return true;
  return /accounts\.google\.com|consent\.google\.com|google\.com\/sorry/i.test(url);
}

async function setBadge(text, color) {
  try {
    await chrome.action.setBadgeText({ text });
    if (color) await chrome.action.setBadgeBackgroundColor({ color });
  } catch {
    // 忽略
  }
}

async function scheduleNextRefresh(cfg, now = new Date()) {
  await chrome.alarms.clear(ALARM_REFRESH);
  if (!cfg.enabled || !cfg.hubUrl) return;
  const nextAt = computeNextScheduledRun(cfg, now);
  await chrome.alarms.create(ALARM_REFRESH, { when: nextAt.getTime() });
}

function stopEventStream() {
  if (streamReconnectTimer) {
    clearTimeout(streamReconnectTimer);
    streamReconnectTimer = null;
  }
  if (streamController) {
    try {
      streamController.abort();
    } catch {
      // ignore
    }
    streamController = null;
  }
  streamConnected = false;
  streamConnecting = false;
}

function scheduleStreamReconnect() {
  if (streamReconnectTimer) return;
  const delay = streamBackoffMs;
  streamBackoffMs = Math.min(30000, streamBackoffMs * 2);
  streamReconnectTimer = setTimeout(() => {
    streamReconnectTimer = null;
    ensureEventStream().catch(() => {});
  }, delay);
}

function handleIncomingCommand(cmd, source) {
  if (!cmd || cmd.action !== 'refresh_now' || !cmd.id) return;
  if (cmd.id === lastHandledCommandId) return;
  lastHandledCommandId = cmd.id;
  console.log(`[GeminiUsage] command received via ${source}:`, cmd.id, cmd.reason || '');
  runCollectorSweep({ commandId: cmd.id, forceReport: true }).catch((err) => {
    console.error('[GeminiUsage] command sweep failed:', err);
  });
}

async function ensureEventStream() {
  if (streamConnected || streamConnecting) return;
  const cfg = await loadHubConfig();
  const reqInfo = buildEventStreamRequest(cfg);
  if (!reqInfo) {
    stopEventStream();
    return;
  }

  streamConnecting = true;
  const controller = new AbortController();
  streamController = controller;

  try {
    const res = await fetch(reqInfo.url, {
      method: 'GET',
      headers: reqInfo.headers,
      signal: controller.signal,
      cache: 'no-store',
    });
    if (!res.ok || !res.body) {
      throw new Error(`SSE HTTP ${res.status}`);
    }

    streamConnecting = false;
    streamConnected = true;
    streamBackoffMs = 3000;
    console.log('[GeminiUsage] SSE connected (instant wake-up ready):', cfg.hubUrl);

    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';

    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true }).replace(/\r\n/g, '\n');

      let sepIdx;
      while ((sepIdx = buffer.indexOf('\n\n')) !== -1) {
        const block = buffer.slice(0, sepIdx);
        buffer = buffer.slice(sepIdx + 2);
        if (!block || block.startsWith(':')) continue;

        let eventName = 'message';
        const dataLines = [];
        for (const line of block.split('\n')) {
          if (line.startsWith('event:')) eventName = line.slice(6).trim();
          else if (line.startsWith('data:')) dataLines.push(line.slice(5).trim());
        }
        if (eventName === 'command' && dataLines.length > 0) {
          try {
            const cmd = JSON.parse(dataLines.join('\n'));
            handleIncomingCommand(cmd, 'sse');
          } catch (err) {
            console.warn('[GeminiUsage] invalid SSE command payload:', err);
          }
        }
      }
    }
  } catch (err) {
    if (!controller.signal.aborted) {
      console.warn('[GeminiUsage] SSE disconnected:', err?.message || err);
    }
  } finally {
    if (streamController === controller) {
      streamController = null;
      streamConnected = false;
      streamConnecting = false;
      if (!controller.signal.aborted) {
        scheduleStreamReconnect();
      }
    }
  }
}

export async function syncAlarms() {
  const cfg = await loadHubConfig();
  await chrome.alarms.clear(ALARM_REFRESH);
  await chrome.alarms.clear(ALARM_HUB_POLL);
  stopEventStream();

  if (cfg.enabled && cfg.hubUrl) {
    // 1-minute alarm acts purely as an MV3 Service Worker reconnect watchdog when SSE drops.
    await chrome.alarms.create(ALARM_HUB_POLL, { periodInMinutes: 1 });
    await scheduleNextRefresh(cfg, new Date());
    await setBadge('ON', '#10b981');
    streamBackoffMs = 3000;
    ensureEventStream().catch(() => {});
  } else {
    await setBadge('', '#64748b');
  }
}

// Self-contained MAIN-world read-only network probe (injected right before Antigravity capture and restored in finally).
// Never reads cookies, tokens, headers, request payloads, or response bodies.
function startMainNetProbeInPage() {
  try {
    if (window.__agyUsageNetProbe?.uninstall) {
      window.__agyUsageNetProbe.uninstall();
    }
    const origOpen = XMLHttpRequest.prototype.open;
    const origSend = XMLHttpRequest.prototype.send;
    const origFetch = window.fetch;
    const t0 = performance.now();
    const events = [];
    const ignoredBizRe =
      /\/(?:ListInstances|RecordClientEvent|PollSignalingMessages|ListConversations)\b|play\.google\.com\/log/i;
    let inFlightBiz = 0;

    const syncDataset = () => {
      try {
        if (document.documentElement) {
          document.documentElement.dataset.agyNetInflight = String(Math.max(0, inFlightBiz));
        }
      } catch {
        // ignore
      }
    };
    const cleanUrl = (u) => String(u || '').split('?')[0];
    const pushEvent = (ev) => {
      if (events.length < 60) events.push(ev);
    };

    XMLHttpRequest.prototype.open = function (method, url) {
      this.__agyNetMeta = { method: String(method || 'GET').toUpperCase(), url: cleanUrl(url) };
      return origOpen.apply(this, arguments);
    };

    XMLHttpRequest.prototype.send = function () {
      const meta = this.__agyNetMeta || { method: 'GET', url: '' };
      const isBiz = Boolean(meta.url) && !ignoredBizRe.test(meta.url);
      const startMs = Math.round(performance.now() - t0);
      const rec = {
        url: meta.url,
        method: meta.method,
        type: 'xhr',
        startMs,
        durMs: 0,
        status: null,
        error: '',
        inFlight: true,
      };
      pushEvent(rec);
      if (isBiz) {
        inFlightBiz += 1;
        syncDataset();
      }
      let settled = false;
      const done = (errMsg) => {
        if (settled) return;
        settled = true;
        rec.inFlight = false;
        rec.durMs = Math.max(0, Math.round(performance.now() - t0) - startMs);
        rec.status = typeof this.status === 'number' ? this.status : 0;
        if (errMsg) rec.error = errMsg;
        if (isBiz) {
          inFlightBiz = Math.max(0, inFlightBiz - 1);
          syncDataset();
        }
      };
      this.addEventListener('loadend', () => done(''));
      this.addEventListener('error', () => done('network_error'));
      this.addEventListener('timeout', () => done('timeout'));
      this.addEventListener('abort', () => done('aborted'));
      return origSend.apply(this, arguments);
    };

    window.fetch = function (input, init) {
      const rawUrl = typeof input === 'string' ? input : input?.url || '';
      const url = cleanUrl(rawUrl);
      const method = String(init?.method || (typeof input === 'object' && input?.method) || 'GET').toUpperCase();
      const isBiz = Boolean(url) && !ignoredBizRe.test(url);
      const startMs = Math.round(performance.now() - t0);
      const rec = {
        url,
        method,
        type: 'fetch',
        startMs,
        durMs: 0,
        status: null,
        error: '',
        inFlight: true,
      };
      pushEvent(rec);
      if (isBiz) {
        inFlightBiz += 1;
        syncDataset();
      }
      const finish = (status, errMsg) => {
        rec.inFlight = false;
        rec.durMs = Math.max(0, Math.round(performance.now() - t0) - startMs);
        rec.status = status;
        if (errMsg) rec.error = errMsg;
        if (isBiz) {
          inFlightBiz = Math.max(0, inFlightBiz - 1);
          syncDataset();
        }
      };
      try {
        return origFetch.apply(this, arguments).then(
          (res) => {
            finish(typeof res?.status === 'number' ? res.status : 0, '');
            return res;
          },
          (err) => {
            finish(0, String(err?.name || err?.message || 'fetch_error').slice(0, 60));
            throw err;
          }
        );
      } catch (err) {
        finish(0, String(err?.name || err?.message || 'fetch_error').slice(0, 60));
        throw err;
      }
    };

    syncDataset();
    window.__agyUsageNetProbe = {
      uninstall() {
        XMLHttpRequest.prototype.open = origOpen;
        XMLHttpRequest.prototype.send = origSend;
        window.fetch = origFetch;
        try {
          delete document.documentElement.dataset.agyNetInflight;
        } catch {
          // ignore
        }
        delete window.__agyUsageNetProbe;
        return { installed: true, events: events.slice() };
      },
    };
    return { installed: true };
  } catch (err) {
    return { installed: false, error: String(err?.message || err) };
  }
}

function stopMainNetProbeInPage() {
  try {
    if (window.__agyUsageNetProbe?.uninstall) {
      return window.__agyUsageNetProbe.uninstall();
    }
    try {
      delete document.documentElement.dataset.agyNetInflight;
    } catch {
      // ignore
    }
    return { installed: false, events: [] };
  } catch (err) {
    return { installed: false, events: [], error: String(err?.message || err) };
  }
}

async function readTabSnapshot(tabId, tabUrl = '') {
  const isAntigravity = /antigravity\.google/i.test(String(tabUrl || ''));
  let mainProbeStarted = false;

  if (isAntigravity) {
    try {
      const startRes = await chrome.scripting.executeScript({
        target: { tabId },
        world: 'MAIN',
        func: startMainNetProbeInPage,
      });
      mainProbeStarted = Boolean(startRes?.[0]?.result?.installed);
    } catch (err) {
      console.warn('[GeminiUsage] MAIN net probe unavailable, falling back to performance API:', err?.message || err);
    }
  }

  try {
    await chrome.scripting.executeScript({
      target: { tabId },
      files: ['src/usageLoadingGuard.js'],
    });
    const results = await chrome.scripting.executeScript({
      target: { tabId },
      files: ['src/contentCapture.js'],
    });
    const snapshot = results?.[0]?.result || null;

    if (mainProbeStarted) {
      mainProbeStarted = false;
      try {
        const stopRes = await chrome.scripting.executeScript({
          target: { tabId },
          world: 'MAIN',
          func: stopMainNetProbeInPage,
        });
        const netData = stopRes?.[0]?.result;
        if (snapshot && Array.isArray(netData?.events)) {
          snapshot.networkEvents = netData.events;
        }
      } catch (err) {
        console.warn('[GeminiUsage] MAIN net probe stop failed:', err?.message || err);
      }
    }
    return snapshot;
  } finally {
    if (mainProbeStarted) {
      try {
        await chrome.scripting.executeScript({
          target: { tabId },
          world: 'MAIN',
          func: stopMainNetProbeInPage,
        });
      } catch {
        // ignore cleanup failure if tab closed
      }
    }
  }
}

async function captureBackgroundUrl(url) {
  let tabId = null;
  const at = new Date().toISOString();
  try {
    const tab = await chrome.tabs.create({ url, active: false });
    tabId = tab.id;
    await waitForTabComplete(tabId);
    await sleep(SPA_SETTLE_DELAY_MS);

    const freshTab = await chrome.tabs.get(tabId);
    if (isLoginOrChallengeUrl(freshTab.url)) {
      return {
        status: 'login_required',
        url,
        at,
        parsed: null,
        message: '跳转到登录/验证页，请先在本 Profile 手动登录',
      };
    }

    const snapshot = await readTabSnapshot(tabId, freshTab.url || url);
    if (!snapshot) {
      return { status: 'no_data', url, at, parsed: null, message: '未能读取页面文本' };
    }
    return { status: 'ok', url, at, parsed: parseGooglePageSnapshot(snapshot, new Date()), message: '读取成功' };
  } catch (err) {
    return { status: 'error', url, at, parsed: null, message: `采集异常：${err?.message || err}` };
  } finally {
    if (tabId !== null) {
      try {
        await chrome.tabs.remove(tabId);
      } catch {
        // 忽略
      }
    }
  }
}

function buildReportFromParsedList(cfg, parsedItems, { commandId = '', preferParsedEmail = false } = {}) {
  let detectedEmail = '';
  let detectedTier = '';
  for (const parsed of parsedItems) {
    if (!parsed) continue;
    if (parsed.email && !detectedEmail) detectedEmail = parsed.email;
    if (parsed.tier && !detectedTier) detectedTier = parsed.tier;
  }

  const resolvedEmail = preferParsedEmail
    ? (detectedEmail || cfg.accountEmail || '')
    : (detectedEmail || cfg.accountEmail || '');

  // Only pass user-configured accountLabel when it belongs to this email; never stamp random nodeId as account name.
  const useExplicitLabel =
    Boolean(cfg.accountLabel) &&
    (!cfg.accountEmail || !resolvedEmail || cfg.accountEmail === resolvedEmail);

  const report = {
    nodeId: cfg.nodeId,
    nodeLabel: cfg.nodeLabel,
    collectorType: 'chrome_extension',
    account: {
      email: resolvedEmail,
      label: useExplicitLabel ? cfg.accountLabel : '',
      tier: detectedTier || cfg.tier || 'ai_pro',
    },
    coding: null,
    video: null,
    commandId: commandId || undefined,
    rawExcerpt: '',
  };

  const excerpts = [];
  for (const parsed of parsedItems) {
    if (!parsed) continue;
    if (parsed.rawExcerpt) excerpts.push(`[${parsed.pageKind}] ${parsed.rawExcerpt}`);

    const isStaleAntigravity =
      parsed.pageKind === 'antigravity_web' &&
      Boolean(parsed.usageFreshness) &&
      !parsed.usageFreshness.fresh;
    const hasFreshCodingData =
      !isStaleAntigravity &&
      (parsed.codingQuota.remainingPct !== null ||
        parsed.codingQuota.weeklyRemainingPct !== null ||
        parsed.codingCooldownMinutes !== null ||
        parsed.weeklyCooldownMinutes !== null ||
        parsed.codingQuota.models.length > 0);

    if (hasFreshCodingData) {
      const prevFresh = report.coding && report.coding.fresh !== false ? report.coding : {};
      report.coding = {
        ...prevFresh,
        remainingPct: parsed.codingQuota.remainingPct ?? prevFresh.remainingPct,
        weeklyRemainingPct: parsed.codingQuota.weeklyRemainingPct ?? prevFresh.weeklyRemainingPct,
        cooldownMinutes: parsed.codingCooldownMinutes ?? prevFresh.cooldownMinutes,
        weeklyCooldownMinutes: parsed.weeklyCooldownMinutes ?? prevFresh.weeklyCooldownMinutes,
        models: parsed.codingQuota.models.length > 0 ? parsed.codingQuota.models : prevFresh.models,
        source: parsed.pageKind,
        fresh: true,
        freshStatus: parsed.usageFreshness?.status || 'fresh',
        staleReason: '',
      };
    } else if (isStaleAntigravity && (!report.coding || report.coding.fresh === false)) {
      // 显式向总端上报「采集失败 / 未确认最新」，总端严格保留历史额度与上次同步时间并醒目标注。
      report.coding = {
        fresh: false,
        freshStatus: parsed.usageFreshness?.status || 'stale',
        staleReason: parsed.usageFreshness?.reason || '未获取到最新额度数据',
        source: parsed.pageKind,
      };
    }

    if (parsed.videoCredits.remaining !== null || parsed.resetDate) {
      report.video = {
        ...(report.video || {}),
        remaining: parsed.videoCredits.remaining ?? report.video?.remaining,
        monthlyTotal: parsed.videoCredits.monthlyTotal ?? report.video?.monthlyTotal,
        resetDate: parsed.resetDate || report.video?.resetDate,
        source: parsed.pageKind,
      };
    }
  }

  report.rawExcerpt = excerpts.join('\n---\n').slice(0, 1100);
  return report;
}

function buildReportsFromParsedList(cfg, parsedItems, { commandId = '' } = {}) {
  // Group parsed pages by detected Google email so a single Chrome Profile that
  // explicitly configures ?authuser=0/1/2 URLs still posts separate per-account reports.
  const buckets = new Map();
  const anonymous = [];
  for (const parsed of parsedItems) {
    if (!parsed) continue;
    if (parsed.email) {
      if (!buckets.has(parsed.email)) buckets.set(parsed.email, []);
      buckets.get(parsed.email).push(parsed);
    } else {
      anonymous.push(parsed);
    }
  }

  if (buckets.size === 0) {
    return [buildReportFromParsedList(cfg, parsedItems, { commandId })];
  }

  // Attach email-less pages (e.g. a Flow page without avatar aria-label) to the first detected account.
  const entries = Array.from(buckets.entries());
  if (anonymous.length > 0) {
    entries[0][1].push(...anonymous);
  }

  return entries.map(([_email, groupItems], idx) => {
    // Only attach commandId on the final report so Hub's QQ refresh waiter wakes after all accounts report.
    const isLast = idx === entries.length - 1;
    return buildReportFromParsedList(cfg, groupItems, {
      commandId: isLast ? commandId : '',
      preferParsedEmail: true,
    });
  });
}

function buildSmokeProbeRecord(parsed) {
  if (!parsed || !parsed.usageProbe) return null;
  return {
    at: new Date().toISOString(),
    url: parsed.url || '',
    email: parsed.email || '',
    freshness: parsed.usageFreshness || null,
    probe: parsed.usageProbe,
    captureSteps: parsed.captureSteps || [],
    observedCoding: {
      remainingPct: parsed.codingQuota?.remainingPct ?? null,
      weeklyRemainingPct: parsed.codingQuota?.weeklyRemainingPct ?? null,
      models: parsed.codingQuota?.models || [],
    },
  };
}

export async function runCollectorSweep({ commandId = '', forceReport = false } = {}) {
  if (isRunning) {
    console.log('[GeminiUsage] sweep skipped (already running), commandId=', commandId);
    return { skipped: true, summary: '正在采集中，请稍候' };
  }

  isRunning = true;
  const sweepStart = Date.now();
  try {
    const cfg = await loadHubConfig();
    const urls = cfg.targetUrls?.length
      ? cfg.targetUrls
      : ['https://antigravity.google.com', 'https://one.google.com/ai/activity', 'https://labs.google/fx/tools/flow'];
    console.log('[GeminiUsage] sweep start:', { nodeId: cfg.nodeId, urlsCount: urls.length, commandId });

    const parsedList = [];
    const entries = [];
    let okCount = 0;
    let loginCount = 0;

    for (let i = 0; i < urls.length; i += 1) {
      const pageStart = Date.now();
      const res = await captureBackgroundUrl(urls[i]);
      const elapsedSec = ((Date.now() - pageStart) / 1000).toFixed(1);
      if (res.status === 'login_required') {
        loginCount += 1;
        entries.push({ url: urls[i], status: 'login_required', message: res.message, at: res.at });
        console.warn('[GeminiUsage] page login_required:', urls[i], `${elapsedSec}s`);
        if (/antigravity\.google/i.test(urls[i])) {
          parsedList.push({
            url: urls[i],
            pageKind: 'antigravity_web',
            email: null,
            tier: null,
            videoCredits: { remaining: null, monthlyTotal: null },
            codingQuota: { remainingPct: null, weeklyRemainingPct: null, models: [] },
            resetDate: null,
            codingCooldownMinutes: null,
            weeklyCooldownMinutes: null,
            captureSteps: ['login_required'],
            usageFreshness: { status: 'login_required', fresh: false, reason: res.message },
            rawExcerpt: '',
            signals: [],
          });
        }
      } else if (res.status !== 'ok' || !res.parsed) {
        entries.push({ url: urls[i], status: res.status, message: res.message, at: res.at });
        console.warn('[GeminiUsage] page error:', urls[i], res.status, res.message, `${elapsedSec}s`);
        if (/antigravity\.google/i.test(urls[i])) {
          parsedList.push({
            url: urls[i],
            pageKind: 'antigravity_web',
            email: null,
            tier: null,
            videoCredits: { remaining: null, monthlyTotal: null },
            codingQuota: { remainingPct: null, weeklyRemainingPct: null, models: [] },
            resetDate: null,
            codingCooldownMinutes: null,
            weeklyCooldownMinutes: null,
            captureSteps: ['capture_error'],
            usageFreshness: { status: res.status || 'error', fresh: false, reason: res.message },
            rawExcerpt: '',
            signals: [],
          });
        }
      } else {
        parsedList.push(res.parsed);
        const hasSignal =
          res.parsed.codingQuota.remainingPct !== null ||
          res.parsed.codingQuota.weeklyRemainingPct !== null ||
          res.parsed.videoCredits.remaining !== null ||
          res.parsed.codingCooldownMinutes !== null ||
          res.parsed.weeklyCooldownMinutes !== null ||
          res.parsed.resetDate !== null;
        const isStaleAntigravity =
          res.parsed.pageKind === 'antigravity_web' &&
          Boolean(res.parsed.usageFreshness) &&
          !res.parsed.usageFreshness.fresh;
        console.log('[GeminiUsage] page parsed:', {
          url: urls[i],
          elapsedSec,
          email: res.parsed.email,
          c5h: res.parsed.codingQuota.remainingPct,
          week: res.parsed.codingQuota.weeklyRemainingPct,
          video: res.parsed.videoCredits.remaining,
          freshness: res.parsed.usageFreshness?.status || 'n/a',
          steps: res.parsed.captureSteps,
        });
        if (isStaleAntigravity) {
          entries.push({
            url: urls[i],
            status: 'stale',
            message: `疑似旧缓存未覆盖：${res.parsed.usageFreshness.reason} (${elapsedSec}s)`,
            at: res.at,
          });
        } else if (hasSignal) {
          okCount += 1;
          const freshTag = res.parsed.usageProbe?.sawLoading
            ? ` · loading ${res.parsed.usageProbe.loadingDurationMs}ms`
            : '';
          entries.push({
            url: urls[i],
            status: 'ok',
            message: `${res.parsed.signals.join(' · ')}${freshTag} (${elapsedSec}s)`,
            at: res.at,
          });
        } else {
          const stepHint = res.parsed.captureSteps?.length ? `（步骤: ${res.parsed.captureSteps.join(' → ')}）` : '';
          entries.push({
            url: urls[i],
            status: 'no_data',
            message: `未命中额度数字 ${elapsedSec}s${stepHint}`,
            at: res.at,
          });
        }
      }
      if (i < urls.length - 1) await sleep(INTER_URL_DELAY_MS);
    }

    const reports = buildReportsFromParsedList(cfg, parsedList, { commandId });
    const primaryReport = reports[0];
    let hubStatus = '未配置总端';
    if ((cfg.enabled || forceReport) && cfg.hubUrl) {
      try {
        for (const rep of reports) {
          await postHubReport(cfg, rep);
        }
        hubStatus = reports.length > 1 ? `已上报 ${reports.length} 个账号至总端` : '已上报总端';
        console.log('[GeminiUsage] sweep reported:', {
          accounts: reports.map((r) => r.account.email || '(unknown)'),
          commandId,
          totalSec: ((Date.now() - sweepStart) / 1000).toFixed(1),
        });
      } catch (err) {
        hubStatus = `上报失败：${err?.message || err}`;
        console.error('[GeminiUsage] sweep report failed:', err);
        if (commandId) {
          await ackHubCommand(cfg, commandId, 'error', err?.message || 'report failed').catch(() => {});
        }
      }
    }

    const agyParsed = parsedList.find((p) => p?.usageProbe);
    const run = await saveLastRun({
      at: new Date().toISOString(),
      summary: `检查 ${urls.length} 页 · 命中 ${okCount} · 需登录 ${loginCount} · ${hubStatus}`,
      report: primaryReport,
      entries,
      smokeProbe: buildSmokeProbeRecord(agyParsed),
    });
    return { skipped: false, run };
  } finally {
    isRunning = false;
  }
}

export async function runActiveTabCapture() {
  const cfg = await loadHubConfig();
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  if (!tab?.id || !tab.url || /^(chrome|edge|about|chrome-extension):/i.test(tab.url)) {
    throw new Error('请先切到已打开的 antigravity.google.com 或 flow.google 标签页');
  }

  const snapshot = await readTabSnapshot(tab.id, tab.url);
  if (!snapshot) throw new Error('未能读取当前标签页文本');

  const parsed = parseGooglePageSnapshot(snapshot, new Date());
  const report = buildReportFromParsedList(cfg, [parsed], { preferParsedEmail: true });
  const isStaleAntigravity =
    parsed.pageKind === 'antigravity_web' &&
    Boolean(parsed.usageFreshness) &&
    !parsed.usageFreshness.fresh;
  const hasQuotaSignal =
    parsed.codingQuota.remainingPct !== null ||
    parsed.codingQuota.weeklyRemainingPct !== null ||
    parsed.videoCredits.remaining !== null;

  let hubStatus = '仅本地解析（未填总端地址）';
  if (cfg.hubUrl) {
    await postHubReport(cfg, report);
    hubStatus = isStaleAntigravity ? '已通知总端保留历史缓存并标注' : '已上报总端';
  }

  const run = await saveLastRun({
    at: new Date().toISOString(),
    summary: isStaleAntigravity
      ? `采集未确认最新 · ${hubStatus}`
      : hasQuotaSignal
        ? `当前页采集成功 · ${hubStatus}`
        : `当前页未命中额度 · ${hubStatus}`,
    report,
    smokeProbe: buildSmokeProbeRecord(parsed),
    entries: [
      {
        url: tab.url,
        status: isStaleAntigravity ? 'stale' : hasQuotaSignal ? 'ok' : 'no_data',
        message: isStaleAntigravity
          ? `${parsed.usageFreshness.reason}`
          : hasQuotaSignal
            ? `${parsed.signals.join(' · ')}${parsed.usageProbe?.sawLoading ? ` · loading ${parsed.usageProbe.loadingDurationMs}ms` : ''}`
            : `未找到额度数字（请先在页面点开「模型选择器 → View Usage」或查看原文）`,
        at: new Date().toISOString(),
      },
    ],
  });
  return { run };
}

async function handlePollAlarm() {
  const cfg = await loadHubConfig();
  if (!cfg.enabled || !cfg.hubUrl) return;
  // When the localhost SSE push stream is healthy, skip redundant HTTP polling.
  if (streamConnected) return;
  ensureEventStream().catch(() => {});
  try {
    const cmd = await pollHubCommand(cfg);
    if (cmd && cmd.action === 'refresh_now') {
      handleIncomingCommand(cmd, 'poll_fallback');
    }
  } catch (err) {
    console.warn('[GeminiUsage] poll hub failed:', err?.message || err);
  }
}

async function handleScheduledRefreshAlarm() {
  const cfg = await loadHubConfig();
  if (!cfg.enabled || !cfg.hubUrl) return;
  const now = new Date();
  try {
    // 自动定时采集严格遵守活跃时段（默认 08:00-22:00），夜间静默不访问 Google。
    if (isWithinActiveWindow(cfg, now)) {
      await runCollectorSweep();
    }
  } finally {
    await scheduleNextRefresh(cfg, new Date());
  }
}

chrome.runtime.onInstalled.addListener(() => syncAlarms());
chrome.runtime.onStartup.addListener(() => syncAlarms());
// Re-establish localhost SSE stream whenever Chrome wakes this MV3 Service Worker.
ensureEventStream().catch(() => {});

chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm.name === ALARM_REFRESH) handleScheduledRefreshAlarm();
  else if (alarm.name === ALARM_HUB_POLL) handlePollAlarm();
});

chrome.runtime.onMessage.addListener((msg, _sender, sendResponse) => {
  if (msg?.type === 'RUN_SWEEP') {
    runCollectorSweep({ forceReport: true })
      .then((res) => sendResponse({ ok: true, ...res }))
      .catch((err) => sendResponse({ ok: false, error: err?.message || String(err) }));
    return true;
  }
  if (msg?.type === 'CAPTURE_ACTIVE_TAB') {
    runActiveTabCapture()
      .then((res) => sendResponse({ ok: true, ...res }))
      .catch((err) => sendResponse({ ok: false, error: err?.message || String(err) }));
    return true;
  }
  if (msg?.type === 'SYNC_ALARMS') {
    syncAlarms()
      .then(() => sendResponse({ ok: true }))
      .catch((err) => sendResponse({ ok: false, error: err?.message || String(err) }));
    return true;
  }
  return false;
});
