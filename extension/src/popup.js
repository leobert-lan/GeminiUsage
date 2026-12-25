import {
  checkHubHealth,
  loadHubConfig,
  loadLastRun,
  saveHubConfig,
} from './hubClient.js';

const $ = (id) => document.getElementById(id);
const esc = (s) => String(s ?? '').replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));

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

async function render() {
  const cfg = await loadHubConfig();
  const last = await loadLastRun();

  const connected = Boolean(cfg.enabled && cfg.hubUrl);
  $('statusDot').classList.toggle('on', connected);
  $('btnOpenHub').classList.toggle('hidden', !cfg.hubUrl);
  $('btnOpenHub').onclick = () => chrome.tabs.create({ url: cfg.hubUrl });

  $('nodeBanner').innerHTML = connected
    ? `🟢 已接入总端 <strong>${esc(cfg.hubUrl)}</strong><br/>节点：${esc(cfg.nodeLabel)} · 每 ${cfg.intervalHours}h 查账 + 1m 远程心跳`
    : '⚪ 尚未接入 Jetson 总端，请切换到「Jetson 接入配置」填写 Tailscale 地址。';

  // Populate config form
  $('cEnabled').value = String(Boolean(cfg.enabled));
  $('cHours').value = String(cfg.intervalHours || 6);
  $('cHubUrl').value = cfg.hubUrl || '';
  $('cToken').value = cfg.token || '';
  $('cTier').value = cfg.tier || 'ai_pro';
  $('cNodeLabel').value = cfg.nodeLabel || '';
  $('cAccLabel').value = cfg.accountLabel || '';
  $('cEmail').value = cfg.accountEmail || '';
  $('cUrls').value = (cfg.targetUrls || []).join('\n');

  // Populate last run
  if (!last) return;
  $('lastAt').textContent = new Date(last.at).toLocaleTimeString();
  $('lastSummary').textContent = last.summary || '';

  const rep = last.report || {};
  const hasCoding = rep.coding && rep.coding.remainingPct !== undefined && rep.coding.remainingPct !== null;
  const hasVideo = rep.video && rep.video.remaining !== undefined && rep.video.remaining !== null;
  if (hasCoding || hasVideo) {
    $('lastMetrics').classList.remove('hidden');
    $('lastMetrics').innerHTML = `
      <div class="metric"><span class="muted xs">💻 编程短窗</span><strong>${hasCoding ? `${rep.coding.remainingPct}%` : '未命中'}</strong></div>
      <div class="metric"><span class="muted xs">🎬 视频积分</span><strong>${hasVideo ? rep.video.remaining : '未命中'}</strong></div>
    `;
  } else {
    $('lastMetrics').classList.add('hidden');
  }

  $('lastEntries').innerHTML = (last.entries || [])
    .map((e) => `<li><strong>[${esc(e.status)}]</strong> ${esc(e.message)}</li>`)
    .join('');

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
    btn.textContent = '🔄 后台采集并上报';
  }
});

$('btnActive').addEventListener('click', async () => {
  const btn = $('btnActive');
  btn.disabled = true;
  try {
    const res = await chrome.runtime.sendMessage({ type: 'CAPTURE_ACTIVE_TAB' });
    await render();
    toast(res?.ok ? res.run.summary : res?.error || '采集失败');
  } catch (err) {
    toast(`失败：${err?.message || err}`);
  } finally {
    btn.disabled = false;
  }
});

$('btnCopyExcerpt').addEventListener('click', async () => {
  await navigator.clipboard.writeText($('excerptText').textContent || '');
  toast('已复制原文片段');
});

$('cfgForm').addEventListener('submit', async (e) => {
  e.preventDefault();
  const prev = await loadHubConfig();
  const next = readForm(prev);
  if (next.enabled && next.hubUrl) {
    const ok = await ensureOriginPermission(next.hubUrl);
    if (!ok) return toast('请允许访问 Jetson 总端地址权限');
  }
  await saveHubConfig(next);
  await chrome.runtime.sendMessage({ type: 'SYNC_ALARMS' });
  await render();
  toast(next.enabled ? '已保存并开启 Jetson 接入' : '已保存配置');
  switchTab('status');
});

$('btnTest').addEventListener('click', async () => {
  try {
    const prev = await loadHubConfig();
    const next = readForm(prev);
    await ensureOriginPermission(next.hubUrl);
    const h = await checkHubHealth(next);
    toast(`连通成功！Rev #${h.revision}`);
  } catch (err) {
    toast(`连通失败：${err?.message || err}`);
  }
});

render();
