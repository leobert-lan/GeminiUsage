(() => {
  const $ = (id) => document.getElementById(id);
  const TOKEN_KEY = 'gemini_hub_token';
  let lastEtag = '';
  let lastData = null;

  const esc = (s) => String(s ?? '').replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
  const getToken = () => localStorage.getItem(TOKEN_KEY) || '';
  const toast = (m) => {
    const t = $('toast');
    t.textContent = m;
    t.classList.remove('hidden');
    clearTimeout(toast._t);
    toast._t = setTimeout(() => t.classList.add('hidden'), 2600);
  };

  async function api(path, opts = {}) {
    const headers = Object.assign({}, opts.headers || {});
    const tk = getToken();
    if (tk) headers['X-Hub-Token'] = tk;
    if (opts.body && typeof opts.body !== 'string') {
      headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(opts.body);
    }
    const res = await fetch(path, { ...opts, headers });
    if (res.status === 304) return { notModified: true };
    if (res.status === 401) {
      $('authBar').classList.remove('hidden');
      throw new Error('需要输入访问密钥 (X-Hub-Token)');
    }
    const json = await res.json();
    if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`);
    return { data: json, etag: res.headers.get('ETag') || '' };
  }

  function relTime(iso) {
    if (!iso) return '从未';
    const sec = Math.max(0, Math.floor((Date.now() - Date.parse(iso)) / 1000));
    if (sec < 60) return `${sec}秒前`;
    if (sec < 3600) return `${Math.floor(sec / 60)}分钟前`;
    return `${Math.floor(sec / 3600)}小时前`;
  }

  function render(d) {
    lastData = d;
    $('authBar').classList.add('hidden');
    const { plan, nodes = [], sentinel = {} } = d;
    const onlineCount = nodes.filter((n) => n.online).length;
    $('metaLine').textContent = `Rev #${d.revision} · 更新于 ${relTime(d.updatedAt)} · ${onlineCount}/${nodes.length} 节点在线`;

    const bc = plan.codingPlan.recommended;
    const bv = plan.videoPlan.recommended;
    $('heroGrid').innerHTML = `
      <div class="card hero">
        <div class="kicker">💻 此刻编程优先推荐</div>
        <div class="big">${bc ? esc(bc.account.label) : '全部冷却中'}</div>
        <div class="muted xs">${
          bc
            ? `${bc.preset.shortName} · 短窗 ${bc.coding.remainingPct}%${bc.coding.weeklyRemainingPct >= 0 ? ` · 周池 ${bc.coding.weeklyRemainingPct}%` : ''} · 得分 ${bc.coding.score}`
            : plan.codingPlan.nextRecovery
              ? `最快回满：${esc(plan.codingPlan.nextRecovery.account.label)} (${plan.codingPlan.nextRecovery.coding.cooldownText})`
              : '点击右上角“远程查余额”或手动添加'
        }</div>
      </div>
      <div class="card hero vid">
        <div class="kicker">🎬 视频积分防浪费优先</div>
        <div class="big">${bv ? esc(bv.account.label) : '无剩余积分'}</div>
        <div class="muted xs">${
          bv
            ? `剩 ${bv.video.remaining}/${bv.video.monthlyTotal} · ${bv.video.daysLeft}天清零 · 约 ${bv.video.estVeoLiteRuns} 条 Veo Lite`
            : '共剩余 0 积分'
        }</div>
      </div>`;

    $('alertsBox').innerHTML = (plan.suggestions || [])
      .map((s) => `<div class="alert ${esc(s.level)}"><strong>${esc(s.title)}</strong><div class="muted xs">${esc(s.detail)}</div></div>`)
      .join('');

    $('nodeStats').textContent = `${onlineCount} 在线 / 共 ${nodes.length}`;
    $('nodesBox').innerHTML = nodes.length
      ? nodes
          .map(
            (n) => `<div class="node-chip">
              <span class="dot ${n.online ? 'on' : ''}"></span>
              <span>${esc(n.label || n.nodeId)}</span>
              <span class="muted">${relTime(n.lastSeenAt)}</span>
              ${n.pendingCommandId ? '<span class="pill wn">执行中</span>' : ''}
              <button class="btn xs" data-trigger="${esc(n.nodeId)}">查余额</button>
            </div>`
          )
          .join('')
      : '<span class="muted xs">尚未有电脑节点接入。在 Chrome 扩展中填入本机 Tailscale 地址后将自动上线。</span>';

    $('accountsBox').innerHTML = (plan.evaluated || []).length
      ? plan.evaluated
          .map((item) => {
            const { account: a, preset, coding: c, video: v } = item;
            const stPill =
              c.status === 'ready'
                ? `<span class="pill ok">可用 ${c.remainingPct}%</span>`
                : c.status === 'low'
                  ? `<span class="pill wn">偏低 ${c.remainingPct}%</span>`
                  : `<span class="pill dg">冷却 ${c.cooldownText}</span>`;
            const modelsHtml = (c.models || []).length
              ? `<div class="models">${c.models.map((m) => `<span class="pill">${esc(m.name)} ${m.remainingPct}%</span>`).join('')}</div>`
              : '';
            return `<article class="card" data-id="${esc(a.id)}">
              <div class="row between">
                <div><strong>${esc(a.label)}</strong> <span class="pill pro">${preset.shortName}</span>
                <div class="muted xs">${esc(a.email || '未填邮箱')} · 同步 ${relTime(a.coding.lastSyncedAt || a.video.lastSyncedAt)}</div></div>
                <button class="btn xs dg" data-del="${esc(a.id)}">删</button>
              </div>
              <div class="box">
                <div class="row between xs"><span>💻 编程 (${c.windowHours}h${c.weeklyRemainingPct >= 0 ? ` / 周 ${c.weeklyRemainingPct}%` : ''})</span>${stPill}</div>
                <div class="bar"><i class="${c.status === 'low' ? 'low' : c.status === 'cooldown' ? 'cd' : ''}" style="width:${c.remainingPct}%"></i></div>
                ${modelsHtml}
                <div class="row">
                  <button class="btn xs ok" data-q="ready">满血</button>
                  <button class="btn xs" data-q="low">30%</button>
                  <button class="btn xs dg" data-q="cooldown">冷却</button>
                </div>
              </div>
              <div class="box">
                <div class="row between xs"><span>🎬 视频积分</span><span class="mono">${v.remaining}/${v.monthlyTotal} (${v.daysLeft}天清零)</span></div>
                <div class="bar"><i class="${v.expiringSoon ? 'urg' : 'vid'}" style="width:${v.remainingPct}%"></i></div>
                <div class="row between xs"><span class="muted">日耗建议 ${v.dailyBurnNeeded} · 约 ${v.estVeoLiteRuns} 条 Lite</span>
                  <div class="row">
                    <button class="btn xs" data-q="spend_lite">-Lite</button>
                    <button class="btn xs" data-q="reset_video">满额</button>
                  </div>
                </div>
              </div>
              ${a.lastRawExcerpt ? `<details style="margin-top:6px"><summary class="muted xs">页面采集原文片段</summary><div class="excerpt">${esc(a.lastRawExcerpt)}</div></details>` : ''}
            </article>`;
          })
          .join('')
      : '<div class="card muted xs">暂无账号记录，可等待电脑扩展上报，或点击“+ 手动添加”。</div>';

    const evs = (sentinel.recentEvents || [])
      .slice(0, 4)
      .map((e) => `<li><a href="${esc(e.link)}" target="_blank" rel="noreferrer" style="color:#38bdf8">${esc(e.title)}</a></li>`)
      .join('');
    $('sentinelBox').innerHTML = `上次巡检：${relTime(sentinel.lastCheckAt)} · ${esc(sentinel.lastStatus || '待运行')}${
      evs ? `<ul style="margin:6px 0 0;padding-left:16px">${evs}</ul>` : ''
    }`;
  }

  async function refresh(force = false) {
    try {
      const headers = !force && lastEtag ? { 'If-None-Match': lastEtag } : {};
      const res = await api('/api/snapshot', { headers });
      if (res.notModified) return;
      lastEtag = res.etag;
      render(res.data);
    } catch (e) {
      toast(e.message);
    }
  }

  async function triggerRemote(nodeId = 'all') {
    try {
      await api('/api/commands/trigger', { method: 'POST', body: { targetNodeId: nodeId, action: 'refresh_now', reason: 'mobile_ui' } });
      toast(nodeId === 'all' ? '已下发全节点查余额指令，约 1 分钟内回报' : `已向 ${nodeId} 下发查余额指令`);
      setTimeout(() => refresh(true), 2500);
    } catch (e) {
      toast(e.message);
    }
  }

  $('btnTriggerAll').onclick = () => triggerRemote('all');
  $('btnReload').onclick = () => refresh(true);
  $('btnSaveToken').onclick = () => {
    localStorage.setItem(TOKEN_KEY, $('hubTokenInput').value.trim());
    lastEtag = '';
    refresh(true);
  };

  $('nodesBox').onclick = (e) => {
    const b = e.target.closest('button[data-trigger]');
    if (b) triggerRemote(b.dataset.trigger);
  };

  $('accountsBox').onclick = async (e) => {
    const del = e.target.closest('button[data-del]');
    if (del && confirm('确定删除该账号？')) {
      await api(`/api/accounts/${encodeURIComponent(del.dataset.del)}`, { method: 'DELETE' });
      toast('已删除');
      return refresh(true);
    }
    const q = e.target.closest('button[data-q]');
    if (q) {
      const id = q.closest('article[data-id]').dataset.id;
      await api(`/api/accounts/${encodeURIComponent(id)}/quick`, { method: 'POST', body: { action: q.dataset.q } });
      toast('已更新状态');
      return refresh(true);
    }
  };

  // Manual account modal
  $('btnAddAcc').onclick = () => {
    $('accForm').reset();
    $('aId').value = '';
    $('accModal').classList.remove('hidden');
  };
  $('btnCloseAcc').onclick = () => $('accModal').classList.add('hidden');
  $('accForm').onsubmit = async (e) => {
    e.preventDefault();
    await api('/api/accounts', {
      method: 'POST',
      body: {
        id: $('aId').value,
        label: $('aLabel').value,
        email: $('aEmail').value,
        tier: $('aTier').value,
        billingResetDay: Number($('aDay').value) || 1,
        coding: { status: 'ready', remainingPct: Number($('aCodingPct').value), weeklyRemainingPct: Number($('aWeekPct').value), windowHours: 5 },
        video: { remaining: Number($('aVideoRem').value), monthlyTotal: Number($('aVideoTotal').value) },
      },
    });
    $('accModal').classList.add('hidden');
    toast('已保存账号');
    refresh(true);
  };

  // Settings modal
  $('btnSettings').onclick = async () => {
    try {
      const { data } = await api('/api/settings');
      const s = data.settings;
      $('cBarkOn').checked = !!s.notify.bark.enabled;
      $('cBarkUrl').value = s.notify.bark.serverUrl || '';
      $('cNtfyOn').checked = !!s.notify.ntfy.enabled;
      $('cNtfyUrl').value = s.notify.ntfy.topicUrl || '';
      $('cQqOn').checked = !!s.notify.onebot.enabled;
      $('cQqUrl').value = s.notify.onebot.apiBaseUrl || '';
      $('cQqType').value = s.notify.onebot.targetType || 'private';
      $('cQqTarget').value = s.notify.onebot.targetId || '';
      $('cQqToken').value = s.notify.onebot.accessToken || '';
      $('cNotifyReset').checked = !!s.notify.notifyOnReset;
      $('cNotifyRemote').checked = !!s.notify.notifyOnRemoteDone;
      $('cFeeds').value = (s.sentinel.feedUrls || []).join('\n');
      $('cfgModal').classList.remove('hidden');
    } catch (e) {
      toast(e.message);
    }
  };
  $('btnCloseCfg').onclick = () => $('cfgModal').classList.add('hidden');
  $('cfgForm').onsubmit = async (e) => {
    e.preventDefault();
    const { data } = await api('/api/settings');
    const cur = data.settings;
    cur.notify.bark = { enabled: $('cBarkOn').checked, serverUrl: $('cBarkUrl').value.trim(), group: 'GeminiUsage' };
    cur.notify.ntfy = { enabled: $('cNtfyOn').checked, topicUrl: $('cNtfyUrl').value.trim() };
    cur.notify.onebot = {
      enabled: $('cQqOn').checked,
      apiBaseUrl: $('cQqUrl').value.trim(),
      accessToken: $('cQqToken').value.trim(),
      targetType: $('cQqType').value,
      targetId: Number($('cQqTarget').value) || 0,
    };
    cur.notify.notifyOnReset = $('cNotifyReset').checked;
    cur.notify.notifyOnRemoteDone = $('cNotifyRemote').checked;
    cur.sentinel.feedUrls = $('cFeeds').value.split('\n').map((x) => x.trim()).filter(Boolean);
    await api('/api/settings', { method: 'PUT', body: cur });
    $('cfgModal').classList.add('hidden');
    toast('设置已保存');
  };

  $('btnTestPush').onclick = async () => {
    try {
      const { data } = await api('/api/notify/test', { method: 'POST' });
      const res = data.results || [];
      if (!res.length) return toast('请先勾选并保存至少一个推送渠道');
      toast(res.map((r) => `${r.channel}:${r.ok ? '成功' : r.detail}`).join(' | '));
    } catch (e) {
      toast(e.message);
    }
  };

  $('btnCheckSentinel').onclick = async () => {
    try {
      const { data } = await api('/api/sentinel/check', { method: 'POST' });
      toast(data.status || '巡检完成');
      refresh(true);
    } catch (e) {
      toast(e.message);
    }
  };

  refresh(true);
  setInterval(() => refresh(false), 30000);
})();
