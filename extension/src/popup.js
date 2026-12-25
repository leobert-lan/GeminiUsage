import {
  checkHubHealth,
  loadHubConfig,
  loadLastRun,
  saveHubConfig,
} from './hubClient.js';

const $ = (id) => document.getElementById(id);
const esc = (s) =>
  String(s ?? '').replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));

function toast(msg) {
  const el = $('toast');
  el.textContent = msg;
  el.classList.remove('hidden');
  clearTimeout(toast._t);
  toast._t = setTimeout(() => el.classList.add('hidden'), 2400);
}

function switchTab(name) {
  document.querySelectorAll('.tab').forEach((b) => b.classList.toggle('active', b.dataset.tab === name));
  $('paneStatus').classList.toggle('hidden', name !== 'status');
  $('paneConfig').classList.toggle('hidden', name !== 'config');
}

async function ensureOriginPermission(hubUrl) {
  if (!hubUrl || !chrome.permissions?.request) return true;
  try {
    const origin = new URL(hubUrl).origin + '/*';
    return await chrome.permissions.request({ origins: [origin] });
  } catch {
    return false;
  }
}

function readForm(prev) {
  return {
    ...prev,
    enabled: $('cEnabled').value === 'true',
    intervalHours: Number($('cHours').value) || 6,
    activeStartHour: Number($('cStartHour').value),
    activeEndHour: Number($('cEndHour').value),
    hubUrl: $('cHubUrl').value.trim().replace(/\/+$/, ''),
    token: $('cToken').value.trim(),
    tier: $('cTier').value,
    nodeLabel: $('cNodeLabel').value.trim(),
    accountLabel: $('cAccLabel').value.trim(),
    accountEmail: $('cEmail').value.trim().toLowerCase(),
    targetUrls: $('cUrls').value
      .split('\n')
      .map((s) => s.trim())
      .filter((s) => /^https?:\/\//i.test(s)),
  };
}

function setMetric(el, value, pctForTone = null) {
  el.className = '';
  if (value === null || value === undefined) {
    el.textContent = '未采集';
    el.classList.add('unk');
    return;
  }
  el.textContent = value;
  if (pctForTone !== null) {
    if (pctForTone === 0) el.classList.add('bad');
    else if (pctForTone <= 35) el.classList.add('warn');
    else el.classList.add('ok');
  }
}

async function render() {
  const cfg = await loadHubConfig();
  const last = await loadLastRun();

  const connected = Boolean(cfg.enabled && cfg.hubUrl);
  $('statusDot').classList.toggle('on', connected);
  $('btnOpenHub').classList.toggle('hidden', !cfg.hubUrl);
  $('btnOpenHub').onclick = () => chrome.tabs.create({ url: cfg.hubUrl });

  const pad2 = (n) => String(n).padStart(2, '0');
  $('nodeBanner').textContent = connected
    ? `已接入 ${cfg.hubUrl} · 每 ${cfg.intervalHours}h (${pad2(cfg.activeStartHour)}:00–${pad2(cfg.activeEndHour)}:00)`
    : '未接入总端，请先切换到「配置」填写总端地址';

  // Populate config form
  $('cEnabled').value = String(Boolean(cfg.enabled));
  $('cHours').value = String(cfg.intervalHours || 6);
  $('cStartHour').value = String(cfg.activeStartHour ?? 8);
  $('cEndHour').value = String(cfg.activeEndHour ?? 22);
  $('cHubUrl').value = cfg.hubUrl || '';
  $('cToken').value = cfg.token || '';
  $('cTier').value = cfg.tier || 'ai_pro';
  $('cNodeLabel').value = cfg.nodeLabel || '';
  $('cAccLabel').value = cfg.accountLabel || '';
  $('cEmail').value = cfg.accountEmail || '';
  $('cUrls').value = (cfg.targetUrls || []).join('\n');

  if (!last) return;
  $('lastAt').textContent = new Date(last.at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  $('lastSummary').textContent = last.summary || '';

  const rep = last.report || {};
  const c5h = rep.coding?.remainingPct;
  const cWeek = rep.coding?.weeklyRemainingPct;
  const vRem = rep.video?.remaining;

  setMetric($('m5h'), c5h !== undefined && c5h !== null ? `${c5h}%` : null, c5h ?? null);
  setMetric($('mWeek'), cWeek !== undefined && cWeek !== null ? `${cWeek}%` : null, cWeek ?? null);
  setMetric($('mVid'), vRem !== undefined && vRem !== null ? String(vRem) : null);

  const models = rep.coding?.models || [];
  if (models.length > 0) {
    $('lastModels').classList.remove('hidden');
    $('lastModels').innerHTML = models
      .map((m) => {
        const w = m.weeklyRemainingPct !== undefined && m.weeklyRemainingPct !== null ? ` / 周 ${m.weeklyRemainingPct}%` : '';
        return `<div class="model-line"><span>${esc(m.name)}</span><span>5H ${m.remainingPct >= 0 ? `${m.remainingPct}%` : '—'}${w}</span></div>`;
      })
      .join('');
  } else {
    $('lastModels').classList.add('hidden');
  }

  const entries = last.entries || [];
  if (entries.length > 0) {
    $('lastEntries').classList.remove('hidden');
    $('lastEntries').innerHTML = entries
      .map((e) => `<li>${esc(e.message)}</li>`)
      .join('');
  } else {
    $('lastEntries').classList.add('hidden');
  }

  if (rep.rawExcerpt) {
    $('excerptBox').classList.remove('hidden');
    $('excerptText').textContent = rep.rawExcerpt;
  } else {
    $('excerptBox').classList.add('hidden');
  }
}

document.querySelectorAll('.tab').forEach((btn) => {
  btn.addEventListener('click', () => switchTab(btn.dataset.tab));
});

$('btnSweep').addEventListener('click', async () => {
  const btn = $('btnSweep');
  btn.disabled = true;
  btn.textContent = '采集中...';
  try {
    const res = await chrome.runtime.sendMessage({ type: 'RUN_SWEEP' });
    await render();
    toast(res?.run?.summary || res?.summary || res?.error || '完成');
  } catch (err) {
    toast(`失败：${err?.message || err}`);
  } finally {
    btn.disabled = false;
    btn.textContent = '后台全量采集';
  }
});

$('btnActive').addEventListener('click', async () => {
  const btn = $('btnActive');
  btn.disabled = true;
  btn.textContent = '采集中...';
  try {
    const res = await chrome.runtime.sendMessage({ type: 'CAPTURE_ACTIVE_TAB' });
    await render();
    toast(res?.ok ? res.run.summary : res?.error || '采集失败');
  } catch (err) {
    toast(`失败：${err?.message || err}`);
  } finally {
    btn.disabled = false;
    btn.textContent = '采集当前页';
  }
});

$('btnCopyExcerpt').addEventListener('click', async () => {
  await navigator.clipboard.writeText($('excerptText').textContent || '');
  toast('已复制原文');
});

$('cfgForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const prev = await loadHubConfig();
  const next = readForm(prev);
  if (next.enabled && next.hubUrl) {
    const ok = await ensureOriginPermission(next.hubUrl);
    if (!ok) return toast('请允许访问总端地址权限');
  }
  await saveHubConfig(next);
  await chrome.runtime.sendMessage({ type: 'SYNC_ALARMS' });
  await render();
  toast(next.enabled ? '已保存并开启接入' : '已保存配置');
  switchTab('status');
});

$('btnTest').addEventListener('click', async () => {
  try {
    const prev = await loadHubConfig();
    const next = readForm(prev);
    await ensureOriginPermission(next.hubUrl);
    const h = await checkHubHealth(next);
    toast(`连通成功 (Rev #${h.revision})`);
  } catch (err) {
    toast(`连通失败：${err?.message || err}`);
  }
});

render();
