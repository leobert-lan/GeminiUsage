(() => {
  const $ = (id) => document.getElementById(id);
  const TOKEN_KEY = 'gemini_hub_token';
  let lastEtag = '';
  let lastData = null;
  let editingNodeId = '';

  const esc = (s) =>
    String(s ?? '').replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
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
    if (!iso) return '未同步';
    const sec = Math.max(0, Math.floor((Date.now() - Date.parse(iso)) / 1000));
    if (sec < 60) return '刚刚';
    if (sec < 3600) return `${Math.floor(sec / 60)}分钟前`;
    if (sec < 86400) return `${Math.floor(sec / 3600)}小时前`;
    return `${Math.floor(sec / 86400)}天前`;
  }

  function pctTone(pct) {
    if (pct < 0) return 'unk';
    if (pct === 0) return 'bad';
    if (pct <= 35) return 'warn';
    return 'ok';
  }

  function statusDotClass(coding) {
    if (!coding.known || coding.status === 'unknown') return '';
    if (coding.status === 'cooldown') return 'bad';
    if (coding.status === 'low') return 'warn';
    return 'ok';
  }

  function renderMeterRow(label, pct, resetText) {
    const known = pct >= 0;
    const tone = pctTone(pct);
    const width = known ? Math.max(0, Math.min(100, pct)) : 0;
    const fillCls = tone === 'warn' ? 'warn' : tone === 'bad' ? 'bad' : '';
    const pctCls = !known ? 'unk' : tone === 'warn' ? 'warn' : tone === 'bad' ? 'bad' : '';
    return `
      <div class="q-row">
        <span class="q-label">${esc(label)}</span>
        <div class="q-track ${known ? '' : 'unk'}">
          ${known ? `<i class="q-fill ${fillCls}" style="width:${width}%"></i>` : ''}
        </div>
        <div class="q-val">
          <span class="q-pct ${pctCls}">${known ? `${pct}%` : '未采集'}</span>
          <span class="q-reset">${esc(resetText || '')}</span>
        </div>
      </div>`;
  }

  function renderModelBreakdown(models) {
    if (!Array.isArray(models) || models.length === 0) return '';
    return `<div class="model-list">${models
      .map((m) => {
        const p5 = m.remainingPct >= 0 ? `${m.remainingPct}%` : '—';
        const pw = m.weeklyRemainingPct !== undefined && m.weeklyRemainingPct !== null && m.weeklyRemainingPct >= 0
          ? `${m.weeklyRemainingPct}%`
          : null;
        return `<div class="model-row">
          <span class="model-name">${esc(m.name)}</span>
          <div class="model-vals">
            <div><span>5H</span>${p5}</div>
            ${pw !== null ? `<div><span>周</span>${pw}</div>` : ''}
          </div>
        </div>`;
      })
      .join('')}</div>`;
  }

  function renderDecision(plan) {
    const bc = plan.codingPlan.recommended;
    const nr = plan.codingPlan.nextRecovery;
    const bv = plan.videoPlan.recommended;
    const staleCount = plan.summary?.codingStaleCount || 0;

    let codingNameHtml;
    let codingMetaHtml;
    let codingKickerBadge = '';
    if (bc) {
      const parts = [];
      if (bc.coding.remainingPct >= 0) parts.push(`5H ${bc.coding.remainingPct}%`);
      if (bc.coding.weeklyRemainingPct >= 0) parts.push(`周池 ${bc.coding.weeklyRemainingPct}%`);
      if (bc.coding.priorityWeight > 0) parts.push(`权重 ${bc.coding.priorityWeight.toFixed(2)}×`);
      const recStaleBadge = bc.coding.stale
        ? `<span class="cache-pill" title="${esc(bc.coding.staleReason || '最近一次采集未拿到最新数据')}">历史缓存</span>`
        : '';
      if (!bc.coding.stale && staleCount > 0) {
        codingKickerBadge = `<span class="cache-pill soft">含 ${staleCount} 个缓存账号</span>`;
      }
      if (bc.coding.stale && bc.coding.lastSyncedAt) {
        parts.push(`缓存自 ${relTime(bc.coding.lastSyncedAt)}`);
      }
      codingNameHtml = `<span class="dec-name-wrap"><span class="dec-name">${esc(bc.account.label)}</span>${recStaleBadge}</span>`;
      codingMetaHtml = `<span class="dec-meta ${bc.coding.stale ? 'warn' : ''}">${esc(parts.join(' · '))}</span>`;
    } else if (nr) {
      const wait = nr.coding.weeklyRemainingPct === 0 && nr.coding.weeklyCooldownText
        ? nr.coding.weeklyCooldownText
        : nr.coding.cooldownText;
      const nrStaleBadge = nr.coding.stale ? `<span class="cache-pill">历史缓存</span>` : '';
      codingNameHtml = `<span class="dec-name-wrap"><span class="dec-name muted">全部冷却中</span>${nrStaleBadge}</span>`;
      codingMetaHtml = `<span class="dec-meta bad">最快 ${esc(nr.account.label)}${wait ? ` (${esc(wait)})` : ''}</span>`;
    } else {
      codingNameHtml = `<span class="dec-name muted">等待采集真实额度</span>`;
      codingMetaHtml = `<span class="dec-meta">点右上角刷新或扩展采集</span>`;
    }

    let videoNameHtml;
    let videoMetaHtml;
    if (bv) {
      const bal = bv.video.monthlyTotal > 0
        ? `${bv.video.remaining.toLocaleString()} / ${bv.video.monthlyTotal.toLocaleString()}`
        : `${bv.video.remaining.toLocaleString()} 积分`;
      const exp = bv.video.daysLeft > 0 ? ` · ${bv.video.daysLeft}天清零` : '';
      videoNameHtml = `<span class="dec-name">${esc(bv.account.label)}</span>`;
      videoMetaHtml = `<span class="dec-meta ${bv.video.expiringSoon ? 'warn' : ''}">${esc(bal + exp)}</span>`;
    } else {
      videoNameHtml = `<span class="dec-name muted">暂无积分数据</span>`;
      videoMetaHtml = `<span class="dec-meta">未采集</span>`;
    }

    $('decisionBar').innerHTML = `
      <div class="dec-cell">
        <div class="dec-kicker-row">
          <span class="dec-kicker">编程首选</span>
          ${codingKickerBadge}
        </div>
        <div class="dec-main">${codingNameHtml}${codingMetaHtml}</div>
      </div>
      <div class="dec-cell">
        <span class="dec-kicker">AI 积分优先</span>
        <div class="dec-main">${videoNameHtml}${videoMetaHtml}</div>
      </div>`;
  }

  function renderNodes(nodes) {
    const onlineCount = nodes.filter((n) => n.online).length;
    const offlineCount = nodes.length - onlineCount;
    $('nodeDot').className = `dot ${onlineCount > 0 ? 'ok' : ''}`;
    $('nodePillText').textContent = !nodes.length
      ? '无节点'
      : offlineCount > 0
        ? `${onlineCount}/${nodes.length} 节点在线`
        : `${onlineCount} 节点在线`;

    const summary = $('nodesSummary');
    if (summary) {
      summary.className = `panel-badge${offlineCount > 0 ? ' warn' : ''}`;
      summary.textContent = !nodes.length
        ? '0 个节点'
        : offlineCount > 0
          ? `${onlineCount} 在线 · ${offlineCount} 离线`
          : `${onlineCount} 在线`;
    }

    const pruneBtn = $('btnPruneOffline');
    if (pruneBtn) {
      pruneBtn.classList.toggle('hidden', offlineCount === 0);
      pruneBtn.textContent = `清理离线 (${offlineCount})`;
    }

    // Do not interrupt an active inline node rename during background polling.
    if (editingNodeId) {
      if (!nodes.some((n) => n.nodeId === editingNodeId)) {
        editingNodeId = '';
      } else if ($('nodesList').querySelector(`input[data-rename-input="${CSS.escape(editingNodeId)}"]`)) {
        return;
      }
    }

    $('nodesList').innerHTML = nodes.length
      ? nodes
          .map((n) => {
            const displayName = n.label || n.nodeId;
            const showIdTag = n.label && n.label !== n.nodeId;
            const metaParts = [];
            if (n.accountEmail) metaParts.push(n.accountEmail);
            metaParts.push(n.online ? `活跃于 ${relTime(n.lastSeenAt)}` : `离线 · ${relTime(n.lastSeenAt)}`);
            if (n.pendingCommandId) metaParts.push('采集中');
            else if (n.lastMessage && n.online) metaParts.push(n.lastMessage);

            if (editingNodeId === n.nodeId) {
              return `<div class="node-row editing" data-node-id="${esc(n.nodeId)}">
                <div class="node-edit-row">
                  <input class="inp node-rename-input" type="text" value="${esc(displayName)}" placeholder="输入节点名称" data-rename-input="${esc(n.nodeId)}" />
                  <div class="node-actions">
                    <button class="btn sm primary" type="button" data-rename-save="${esc(n.nodeId)}">保存</button>
                    <button class="btn sm" type="button" data-rename-cancel="1">取消</button>
                  </div>
                </div>
              </div>`;
            }

            const nodeDotCls = !n.online ? '' : n.lastStatus === 'warn' ? 'warn' : 'ok';
            const isWSL = n.collectorType === 'wsl_agy';
            const roleTag = isWSL
              ? '<span class="node-role-tag wsl">WSL · 托管实例</span>'
              : '<span class="node-role-tag chrome">外部节点</span>';
            return `<div class="node-row ${n.online ? '' : 'offline'}" data-node-id="${esc(n.nodeId)}">
              <div class="node-info">
                <span class="dot ${nodeDotCls}"></span>
                <div class="node-text">
                  <div class="node-title-row">
                    <span class="node-name">${esc(displayName)}</span>
                    ${roleTag}
                    ${showIdTag ? `<code class="node-id-tag">${esc(n.nodeId)}</code>` : ''}
                    ${n.online ? '' : '<span class="node-state-tag">离线</span>'}
                  </div>
                  <div class="node-meta">${esc(metaParts.join(' · '))}</div>
                </div>
              </div>
              <div class="node-actions">
                <button class="btn sm" type="button" data-node-trigger="${esc(n.nodeId)}" ${n.online ? '' : 'title="节点离线，指令将在其上线后生效"'}>采集</button>
                <button class="btn sm" type="button" data-node-rename="${esc(n.nodeId)}">改名</button>
                ${isWSL ? '' : `<button class="btn sm danger" type="button" data-node-delete="${esc(n.nodeId)}" data-node-label="${esc(displayName)}" data-node-online="${n.online ? '1' : '0'}">删除</button>`}
              </div>
            </div>`;
          })
          .join('')
      : '<div class="muted xs">尚未配置 WSL 受控实例。点击右上角齿轮即可启用并填写账号列表。</div>';

    if (editingNodeId) {
      const inp = $('nodesList').querySelector('input[data-rename-input]');
      if (inp) {
        inp.focus();
        inp.select();
      }
    }
  }

  function render(d) {
    lastData = d;
    $('authBar').classList.add('hidden');
    const { plan, nodes = [], sentinel = {} } = d;

    // 顶栏同步时间只统计确认新鲜的真实同步时刻，避免采集失败推进 UpdatedAt 误导为“刚刚同步”。
    let latestConfirmedIso = '';
    let latestConfirmedMs = 0;
    for (const item of plan.evaluated || []) {
      for (const ts of [item.account?.coding?.lastSyncedAt, item.account?.video?.lastSyncedAt]) {
        if (!ts) continue;
        const ms = Date.parse(ts);
        if (Number.isFinite(ms) && ms > latestConfirmedMs) {
          latestConfirmedMs = ms;
          latestConfirmedIso = ts;
        }
      }
    }
    const staleCount = plan.summary?.codingStaleCount || 0;
    const syncAgeEl = $('syncAge');
    syncAgeEl.className = `sync-age${staleCount > 0 ? ' warn' : ''}`;
    syncAgeEl.textContent = staleCount > 0
      ? `${latestConfirmedIso ? `上次同步 ${relTime(latestConfirmedIso)}` : '未同步'} · ${staleCount} 项缓存警告`
      : relTime(latestConfirmedIso || d.updatedAt);
    renderNodes(nodes);
    renderDecision(plan);

    // Sentinel is paused by default; keep event strip hidden
    $('eventStrip').classList.add('hidden');

    const ranked = plan.codingPlan.ranking || plan.evaluated || [];
    const topPickId = plan.codingPlan.recommended?.account?.id || '';

    if (ranked.length === 0) {
      $('accountsBox').innerHTML = `
        <div class="empty-card">
          <div>尚无账号额度数据</div>
          <p>在电脑 Chrome 扩展中点击「后台采集」或打开 Antigravity 页面点击「采集当前页」，也可点击右上角 + 手动添加。</p>
        </div>`;
      return;
    }

    $('accountsBox').innerHTML = ranked
      .map((item) => {
        const { account: a, preset, coding: c, video: v } = item;
        const syncIso = a.coding.lastSyncedAt || a.video.lastSyncedAt;
        const subParts = [];
        if (a.email) subParts.push(a.email);
        if (c.stale) {
          subParts.push(a.coding.lastSyncedAt ? `上次成功 ${relTime(a.coding.lastSyncedAt)}` : '尚无成功同步');
        } else if (syncIso) {
          subParts.push(relTime(syncIso));
        }

        const staleTagHtml = c.stale
          ? `<span class="stale-tag" title="${esc(c.staleReason || '最近一次采集未拿到最新数据')}">采集失败 · 历史缓存</span>`
          : '';
        const staleStripHtml = c.stale
          ? `<div class="stale-strip">
              <span class="stale-strip-icon" aria-hidden="true">⚠</span>
              <span class="stale-strip-text">最近采集失败${c.lastAttemptAt ? `（${esc(relTime(c.lastAttemptAt))}）` : ''}：${esc(c.staleReason || '未获取到最新数据')} · 以下保留历史缓存</span>
            </div>`
          : '';

        const reset5h = c.cooldownText ? `${c.cooldownText}` : '';
        const resetW = c.weeklyCooldownText ? `${c.weeklyCooldownText}` : '';

        let paceHtml = '';
        if (c.known && c.status !== 'cooldown' && c.priorityWeight > 0) {
          const paceParts = [];
          if (c.weeklyRemainingPct >= 0 && c.weeklyRatePerDay > 0) {
            paceParts.push(`周 ${Math.round(c.weeklyRatePerDay)}%/天 (${c.weeklyDensity.toFixed(1)}×)`);
          }
          if (c.remainingPct >= 0 && c.fiveHourRate > 0) {
            paceParts.push(`5H ${Math.round(c.fiveHourRate)}%/h`);
          }
          const isTop = a.id === topPickId;
          paceHtml = `<div class="pace-foot">
            <span class="pace-detail">${esc(paceParts.join(' · '))}</span>
            <span class="weight-pill ${isTop ? 'top' : ''}" title="双窗单位时间密度权重（周池 0.65 × 5H 饱和 0.35，满额未开窗 Pro 基准 = 1.00×）">权重 ${c.priorityWeight.toFixed(2)}×</span>
          </div>`;
        }

        let creditsHtml;
        if (v.known) {
          const bal = v.monthlyTotal > 0
            ? `${v.remaining.toLocaleString()} / ${v.monthlyTotal.toLocaleString()}`
            : `${v.remaining.toLocaleString()}`;
          const exp = v.daysLeft > 0
            ? `<span class="credits-exp ${v.expiringSoon ? 'warn' : ''}">${v.daysLeft}天清零</span>`
            : '';
          creditsHtml = `<span class="credits-val">${bal}</span>${exp}`;
        } else {
          creditsHtml = `<span class="credits-val unk">未采集</span>`;
        }

        // Surface diagnostic excerpt when quota is uncaptured or latest capture failed
        const diagHtml = (!c.known || c.stale) && a.lastRawExcerpt
          ? `<details class="diag">
              <summary>${c.stale ? '最近采集失败 · 查看抓取原文' : '未命中额度数字 · 查看抓取原文'}</summary>
              <div class="excerpt">${esc(a.lastRawExcerpt)}</div>
            </details>`
          : '';

        return `<article class="acc-card ${a.id === topPickId ? 'top-pick' : ''} ${c.stale ? 'is-stale' : ''}" data-id="${esc(a.id)}">
          <div class="acc-head">
            <div class="acc-id">
              <div class="acc-title-row">
                <span class="dot ${c.stale ? 'warn' : statusDotClass(c)}"></span>
                <span class="acc-name">${esc(a.label)}</span>
                <span class="tier-tag ${preset.id === 'ai_ultra' ? 'ultra' : ''}">${esc(preset.shortName)}</span>
                ${staleTagHtml}
              </div>
              <div class="acc-sub">${esc(subParts.join(' · ') || '尚未同步')}</div>
            </div>
            <button class="acc-edit" type="button" data-edit="${esc(a.id)}">校准</button>
          </div>

          ${staleStripHtml}

          <div class="quota-rows">
            ${renderMeterRow('5H 额度', c.remainingPct, reset5h)}
            ${renderMeterRow('周总额度', c.weeklyRemainingPct, resetW)}
          </div>

          ${paceHtml}

          ${renderModelBreakdown(c.models)}

          <div class="credits-foot">
            <span class="q-label">AI 积分</span>
            <div>${creditsHtml}</div>
          </div>

          ${diagHtml}
        </article>`;
      })
      .join('');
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
    const btn = $('btnTriggerAll');
    btn.disabled = true;
    try {
      const { data } = await api('/api/commands/trigger', {
        method: 'POST',
        body: { targetNodeId: nodeId, action: 'refresh_now', reason: 'web_ui' },
      });
      const wslCnt = data?.wslTriggered || 0;
      const flowCnt = data?.flowTriggered || 0;
      if (wslCnt > 0) {
        const flowHint = flowCnt > 0 ? `（并后台同步 ${flowCnt} 个 Flow 积分）` : '';
        toast(`已触发 ${wslCnt} 个 WSL 实例实时查询${flowHint}`);
        setTimeout(() => refresh(true), 2500);
        setTimeout(() => refresh(true), 7000);
      } else {
        toast('尚未启用 WSL 实例，请先在右上角设置中配置');
      }
    } catch (e) {
      toast(e.message);
    } finally {
      setTimeout(() => { btn.disabled = false; }, 1200);
    }
  }

  function openAccountModal(accountId = '') {
    $('accForm').reset();
    if (!accountId) {
      $('accModalTitle').textContent = '添加账号';
      $('aId').value = '';
      $('aCodingPct').value = '-1';
      $('aWeekPct').value = '-1';
      $('aVideoRem').value = '-1';
      $('aVideoTotal').value = '0';
      $('aDay').value = '0';
      $('quickActionsBar').classList.add('hidden');
      $('accModal').classList.remove('hidden');
      return;
    }

    const found = (lastData?.plan?.evaluated || []).find((x) => x.account.id === accountId);
    if (!found) return;
    const a = found.account;
    $('accModalTitle').textContent = `校准 · ${a.label}`;
    $('aId').value = a.id;
    $('aLabel').value = a.label || '';
    $('aEmail').value = a.email || '';
    $('aTier').value = a.tier || 'ai_pro';
    $('aDay').value = String(a.billingResetDay || 0);
    $('aCodingPct').value = String(a.coding.remainingPct);
    $('aWeekPct').value = String(a.coding.weeklyRemainingPct);
    $('aVideoRem').value = String(a.video.remaining);
    $('aVideoTotal').value = String(a.video.monthlyTotal || 0);
    $('quickActionsBar').classList.remove('hidden');
    $('accModal').classList.remove('hidden');
  }

  // Event bindings
  $('btnTriggerAll').onclick = () => triggerRemote('all');
  $('btnAddAcc').onclick = () => openAccountModal('');
  $('btnNodes').onclick = () => {
    const panel = $('nodesPanel');
    if (!panel) return;
    panel.scrollIntoView({ behavior: 'smooth', block: 'start' });
    panel.classList.remove('flash');
    void panel.offsetWidth;
    panel.classList.add('flash');
  };
  $('btnCloseAcc').onclick = () => $('accModal').classList.add('hidden');
  $('btnCloseCfg').onclick = () => $('cfgModal').classList.add('hidden');

  // Close modals on backdrop click
  ['accModal', 'cfgModal'].forEach((id) => {
    $(id).addEventListener('click', (e) => {
      if (e.target === $(id)) $(id).classList.add('hidden');
    });
  });

  $('btnSaveToken').onclick = () => {
    localStorage.setItem(TOKEN_KEY, $('hubTokenInput').value.trim());
    lastEtag = '';
    refresh(true);
  };

  async function saveNodeRename(nodeId) {
    const inp = $('nodesList').querySelector(`input[data-rename-input="${CSS.escape(nodeId)}"]`);
    if (!inp) return;
    const label = inp.value.trim();
    try {
      await api(`/api/nodes/${encodeURIComponent(nodeId)}`, {
        method: 'PUT',
        body: { label },
      });
      editingNodeId = '';
      toast(label ? `节点已改名为「${label}」` : '已恢复默认节点名');
      refresh(true);
    } catch (e) {
      toast(e.message);
    }
  }

  $('btnPruneOffline').onclick = async () => {
    if (!confirm('确定删除全部离线节点？活跃在线的节点不受影响。')) return;
    try {
      const { data } = await api('/api/nodes/offline', { method: 'DELETE' });
      toast(data.count > 0 ? `已清理 ${data.count} 个离线节点` : '当前没有需要清理的离线节点');
      refresh(true);
    } catch (e) {
      toast(e.message);
    }
  };

  $('nodesList').onclick = async (e) => {
    const trig = e.target.closest('button[data-node-trigger]');
    if (trig) {
      triggerRemote(trig.dataset.nodeTrigger);
      return;
    }
    const ren = e.target.closest('button[data-node-rename]');
    if (ren) {
      editingNodeId = ren.dataset.nodeRename;
      renderNodes(lastData?.nodes || []);
      return;
    }
    const save = e.target.closest('button[data-rename-save]');
    if (save) {
      await saveNodeRename(save.dataset.renameSave);
      return;
    }
    if (e.target.closest('button[data-rename-cancel]')) {
      editingNodeId = '';
      renderNodes(lastData?.nodes || []);
      return;
    }
    const del = e.target.closest('button[data-node-delete]');
    if (del) {
      const id = del.dataset.nodeDelete;
      const label = del.dataset.nodeLabel || id;
      const isOnline = del.dataset.nodeOnline === '1';
      const msg = isOnline
        ? `节点「${label}」当前在线。若对应 Chrome 扩展仍开启，删除后下次心跳会重新上线。\n确定删除？`
        : `确定删除旧节点「${label}」(${id})？`;
      if (!confirm(msg)) return;
      try {
        await api(`/api/nodes/${encodeURIComponent(id)}`, { method: 'DELETE' });
        if (editingNodeId === id) editingNodeId = '';
        toast(`已删除节点「${label}」`);
        refresh(true);
      } catch (err) {
        toast(err.message);
      }
    }
  };

  $('nodesList').onkeydown = (e) => {
    const inp = e.target.closest('input[data-rename-input]');
    if (!inp) return;
    if (e.key === 'Enter') {
      e.preventDefault();
      saveNodeRename(inp.dataset.renameInput);
    } else if (e.key === 'Escape') {
      e.preventDefault();
      editingNodeId = '';
      renderNodes(lastData?.nodes || []);
    }
  };

  $('accountsBox').onclick = (e) => {
    const edit = e.target.closest('button[data-edit]');
    if (edit) openAccountModal(edit.dataset.edit);
  };

  $('quickActionsBar').onclick = async (e) => {
    const id = $('aId').value;
    if (!id) return;
    if (e.target.id === 'btnDeleteAcc') {
      if (!confirm('确定删除该账号？')) return;
      await api(`/api/accounts/${encodeURIComponent(id)}`, { method: 'DELETE' });
      $('accModal').classList.add('hidden');
      toast('已删除账号');
      return refresh(true);
    }
    const q = e.target.closest('button[data-quick]');
    if (q) {
      await api(`/api/accounts/${encodeURIComponent(id)}/quick`, {
        method: 'POST',
        body: { action: q.dataset.quick },
      });
      $('accModal').classList.add('hidden');
      toast('已更新状态');
      return refresh(true);
    }
  };

  $('accForm').onsubmit = async (e) => {
    e.preventDefault();
    const id = $('aId').value;
    const prev = (lastData?.plan?.evaluated || []).find((x) => x.account.id === id)?.account;
    const rem5h = Number($('aCodingPct').value);
    const remWeek = Number($('aWeekPct').value);
    const vidRem = Number($('aVideoRem').value);
    const vidTot = Number($('aVideoTotal').value);

    await api('/api/accounts', {
      method: 'POST',
      body: {
        id,
        label: $('aLabel').value.trim(),
        email: $('aEmail').value.trim(),
        tier: $('aTier').value,
        billingResetDay: Number($('aDay').value) || 0,
        lastNodeId: prev?.lastNodeId || '',
        lastRawExcerpt: prev?.lastRawExcerpt || '',
        coding: {
          status: '',
          remainingPct: Number.isFinite(rem5h) ? rem5h : -1,
          weeklyRemainingPct: Number.isFinite(remWeek) ? remWeek : -1,
          windowHours: prev?.coding?.windowHours || 5,
          models: prev?.coding?.models || [],
          source: 'manual',
          lastSyncedAt: new Date().toISOString(),
        },
        video: {
          remaining: Number.isFinite(vidRem) ? vidRem : -1,
          monthlyTotal: Number.isFinite(vidTot) ? vidTot : 0,
          resetDate: prev?.video?.resetDate || '',
          source: 'manual',
          lastSyncedAt: vidRem >= 0 ? new Date().toISOString() : prev?.video?.lastSyncedAt || '',
        },
      },
    });
    $('accModal').classList.add('hidden');
    toast('已保存');
    refresh(true);
  };

  function renderQQStatus(st, cfg) {
    const badge = $('qqStatusBadge');
    const detail = $('qqStatusDetail');
    const state = st?.state || 'disabled';
    badge.className = 'qq-status';
    if (state === 'connected') {
      badge.classList.add('ok');
      badge.textContent = cfg?.targetOpenId ? '已连接 · 已绑定' : '已连接 · 待绑定';
      const botName = st.botUsername ? `机器人「${st.botUsername}」` : 'WebSocket';
      const modeMap = {
        'markdown+keyboard': 'Markdown + 底部按钮',
        markdown: 'Markdown 卡片 + 快捷指令',
        text: '纯文本',
      };
      const extras = [];
      if (st.richMode) extras.push(`消息形态：${modeMap[st.richMode] || st.richMode}`);
      if (st.menuStatus) extras.push(`底部菜单：${st.menuStatus}`);
      const suffix = extras.length ? ` ｜ ${extras.join(' · ')}` : '';
      detail.textContent = (cfg?.targetOpenId
        ? `${botName}在线，可直接在 QQ 发送或点击「额度」「刷新」「节点」。`
        : `${botName}已上线，请现在打开手机 QQ 给机器人发送「绑定」完成自动绑定。`) + suffix;
    } else if (state === 'connecting') {
      badge.classList.add('warn');
      badge.textContent = '连接中';
      detail.textContent = '正在向腾讯网关换票并建立 WebSocket 长连接...';
    } else if (state === 'error') {
      badge.classList.add('bad');
      badge.textContent = '连接异常';
      detail.textContent = st.lastError || '网关连接失败，请核对 AppID / AppSecret 或网络出口。';
    } else {
      badge.textContent = '未启用';
      detail.textContent = st?.lastError || '填入 AppID 与 AppSecret 保存后自动连线；首次私聊机器人发「绑定」即可写入 OpenID。';
    }
  }

  function formatWSLProfilesText(profiles) {
    if (!Array.isArray(profiles) || profiles.length === 0) return '';
    return profiles
      .map((p) => {
        const prefix = p.enabled === false ? '# ' : '';
        return `${prefix}${p.id} | ${p.email || ''} | ${p.label || ''} | ${p.tier || 'ai_pro'}`;
      })
      .join('\n');
  }

  function parseWSLProfilesText(raw) {
    const out = [];
    for (const line of String(raw || '').split(/\r?\n/)) {
      let s = line.trim();
      if (!s) continue;
      let enabled = true;
      if (s.startsWith('#')) {
        enabled = false;
        s = s.replace(/^#+\s*/, '');
      }
      const parts = s.split('|').map((x) => x.trim());
      const id = (parts[0] || '').toLowerCase().replace(/[^a-z0-9_-]/g, '');
      if (!id) continue;
      out.push({
        id,
        email: (parts[1] || '').toLowerCase(),
        label: parts[2] || '',
        tier: parts[3] || 'ai_pro',
        enabled,
      });
    }
    return out;
  }

  function renderWSLStatus(st) {
    const badge = $('wslStatusBadge');
    const detail = $('wslStatusDetail');
    if (!badge || !detail) return;
    badge.className = 'qq-status';
    if (!st) {
      badge.textContent = '未检测';
      return;
    }
    if (st.error) {
      badge.classList.add('bad');
      badge.textContent = '环境异常';
      detail.textContent = st.error;
      return;
    }
    if (!st.distroReady || !st.binaryReady) {
      badge.classList.add('warn');
      badge.textContent = '待安装';
      detail.textContent = `未检测到 ${st.distro || 'GeminiAgyWSL'} 或 ${st.binaryPath || '/usr/local/bin/agy'}`;
      return;
    }
    const profs = Array.isArray(st.profiles) ? st.profiles : [];
    const authed = profs.filter((p) => p.authenticated).length;
    const unauthedNames = profs.filter((p) => p.enabled && !p.authenticated).map((p) => p.id);
    if (st.enabled && profs.length > 0 && unauthedNames.length === 0) {
      badge.classList.add('ok');
      badge.textContent = `就绪 · agy ${st.agyVersion || ''}`.trim();
      detail.textContent = `WSL「${st.distro}」正常，${authed}/${profs.length} 个账号实例已检测到登录凭证。`;
    } else if (profs.length > 0 && unauthedNames.length > 0) {
      badge.classList.add('warn');
      badge.textContent = `待登录 (${authed}/${profs.length})`;
      detail.textContent = `WSL「${st.distro}」已装 agy ${st.agyVersion || ''}；以下实例尚未登录：${unauthedNames.join(', ')}（运行 wsl-agy.ps1 login <id>）。`;
    } else {
      badge.classList.add('ok');
      badge.textContent = `环境就绪 · agy ${st.agyVersion || ''}`.trim();
      detail.textContent = `WSL「${st.distro}」已就绪，请在下方填写账号实例并勾选启用。`;
    }
  }

  async function probeWSLStatus() {
    try {
      const { data } = await api('/api/wsl/status');
      renderWSLStatus(data.status);
    } catch (e) {
      renderWSLStatus({ error: e.message });
    }
  }

  function renderFlowStatus(st) {
    const badge = $('flowStatusBadge');
    const detail = $('flowStatusDetail');
    if (!badge || !detail) return;
    badge.className = 'qq-status';
    if (!st) {
      badge.textContent = '未检测';
      return;
    }
    if (st.error) {
      badge.classList.add('bad');
      badge.textContent = '浏览器缺失';
      detail.textContent = st.error;
      return;
    }
    const profs = Array.isArray(st.profiles) ? st.profiles : [];
    const ready = profs.filter((p) => p.hasProfile).length;
    const pending = profs.filter((p) => !p.hasProfile).map((p) => p.id);
    if (st.enabled && profs.length > 0 && pending.length === 0) {
      badge.classList.add('ok');
      badge.textContent = `就绪 (${ready}/${profs.length})`;
      detail.textContent = `已检测到本机浏览器，全部 ${ready} 个隔离目录已初始化，平时无常驻进程。`;
    } else if (profs.length > 0 && pending.length > 0) {
      badge.classList.add('warn');
      badge.textContent = `待登录 (${ready}/${profs.length})`;
      detail.textContent = `以下账号尚未初始化 Flow 登录目录：${pending.join(', ')}（运行 flow-browser.ps1 login <id>）。`;
    } else {
      badge.classList.add('ok');
      badge.textContent = '浏览器就绪';
      detail.textContent = `已检测到本机浏览器，配置上方账号后即可使用。`;
    }
  }

  async function probeFlowStatus() {
    try {
      const { data } = await api('/api/flow/status');
      renderFlowStatus(data.status);
    } catch (e) {
      renderFlowStatus({ error: e.message });
    }
  }

  $('btnSettings').onclick = async () => {
    try {
      const { data } = await api('/api/settings');
      const s = data.settings;
      const qb = s.notify.qqbot || {};
      const wsl = s.wsl || {};
      const fl = s.flow || {};
      $('cWslOn').checked = !!wsl.enabled;
      $('cWslDistro').value = wsl.distro || 'GeminiAgyWSL';
      $('cWslInterval').value = String(wsl.intervalMinutes ?? 60);
      $('cWslStartHour').value = String(wsl.activeStartHour ?? 8);
      $('cWslEndHour').value = String(wsl.activeEndHour ?? 22);
      $('cWslProfiles').value = formatWSLProfilesText(wsl.profiles || []);
      $('cFlowOn').checked = !!fl.enabled;
      $('cFlowInterval').value = String(fl.intervalHours ?? 6);
      $('cFlowChrome').value = fl.chromePath || '';
      $('cBarkOn').checked = !!s.notify.bark.enabled;
      $('cBarkUrl').value = s.notify.bark.serverUrl || '';
      $('cNtfyOn').checked = !!s.notify.ntfy.enabled;
      $('cNtfyUrl').value = s.notify.ntfy.topicUrl || '';
      $('cQqOn').checked = !!qb.enabled;
      $('cQqAppId').value = qb.appId || '';
      $('cQqSecret').value = qb.appSecret || '';
      $('cQqScene').value = qb.targetType || 'c2c';
      $('cQqOpenId').value = qb.targetOpenId || '';
      $('cNotifyRemote').checked = !!s.notify.notifyOnRemoteDone;
      renderQQStatus(data.qqbotStatus, qb);
      $('cfgModal').classList.remove('hidden');
      probeWSLStatus();
      probeFlowStatus();
    } catch (e) {
      toast(e.message);
    }
  };

  $('cfgForm').onsubmit = async (e) => {
    e.preventDefault();
    const { data } = await api('/api/settings');
    const cur = data.settings;
    cur.wsl = {
      ...(cur.wsl || {}),
      enabled: $('cWslOn').checked,
      distro: $('cWslDistro').value.trim() || 'GeminiAgyWSL',
      binaryPath: cur.wsl?.binaryPath || '/usr/local/bin/agy',
      profilesRoot: cur.wsl?.profilesRoot || '/var/lib/agy-profiles',
      intervalMinutes: Math.max(0, Number($('cWslInterval').value) || 0),
      activeStartHour: Number($('cWslStartHour').value),
      activeEndHour: Number($('cWslEndHour').value),
      timeoutSeconds: cur.wsl?.timeoutSeconds || 35,
      profiles: parseWSLProfilesText($('cWslProfiles').value),
    };
    cur.flow = {
      ...(cur.flow || {}),
      enabled: $('cFlowOn').checked,
      chromePath: $('cFlowChrome').value.trim(),
      profilesDir: cur.flow?.profilesDir || '',
      targetUrl: cur.flow?.targetUrl || 'https://labs.google/fx/tools/flow',
      intervalHours: Math.max(0, Number($('cFlowInterval').value) || 0),
      activeStartHour: cur.wsl.activeStartHour,
      activeEndHour: cur.wsl.activeEndHour,
      timeoutSeconds: cur.flow?.timeoutSeconds || 30,
    };
    cur.notify.bark = { enabled: $('cBarkOn').checked, serverUrl: $('cBarkUrl').value.trim(), group: 'GeminiUsage' };
    cur.notify.ntfy = { enabled: $('cNtfyOn').checked, topicUrl: $('cNtfyUrl').value.trim() };
    cur.notify.qqbot = {
      enabled: $('cQqOn').checked,
      appId: $('cQqAppId').value.trim(),
      appSecret: $('cQqSecret').value.trim(),
      targetType: $('cQqScene').value || 'c2c',
      targetOpenId: $('cQqOpenId').value.trim(),
      apiBaseUrl: cur.notify.qqbot?.apiBaseUrl || '',
    };
    cur.notify.notifyOnRemoteDone = $('cNotifyRemote').checked;
    const saved = await api('/api/settings', { method: 'PUT', body: cur });
    renderQQStatus(saved.data.qqbotStatus, saved.data.settings.notify.qqbot);
    $('cfgModal').classList.add('hidden');
    toast('设置已保存并生效');
    refresh(true);
  };

  $('btnCheckFlow').onclick = async () => {
    const btn = $('btnCheckFlow');
    btn.disabled = true;
    try {
      await probeFlowStatus();
      toast('已完成 Flow 状态检测');
    } finally {
      btn.disabled = false;
    }
  };

  $('btnRefreshFlow').onclick = async () => {
    const btn = $('btnRefreshFlow');
    btn.disabled = true;
    try {
      const { data } = await api('/api/flow/refresh', { method: 'POST', body: { targetId: 'all' } });
      toast(`Flow 采集完成：${data.okCount}/${data.total} 个账号成功`);
      refresh(true);
    } catch (e) {
      toast(e.message);
    } finally {
      btn.disabled = false;
    }
  };

  $('btnCheckWsl').onclick = async () => {
    const btn = $('btnCheckWsl');
    btn.disabled = true;
    try {
      await probeWSLStatus();
      toast('已完成 WSL 状态检测');
    } finally {
      btn.disabled = false;
    }
  };

  $('btnRefreshWsl').onclick = async () => {
    const btn = $('btnRefreshWsl');
    btn.disabled = true;
    try {
      const { data } = await api('/api/wsl/refresh', { method: 'POST', body: { targetNodeId: 'all' } });
      toast(`WSL 采集完成：${data.freshCount}/${data.total} 个账号成功`);
      refresh(true);
    } catch (e) {
      toast(e.message);
    } finally {
      btn.disabled = false;
    }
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

  $('btnSyncMenu').onclick = async () => {
    const btn = $('btnSyncMenu');
    btn.disabled = true;
    try {
      const { data } = await api('/api/qqbot/menu', { method: 'POST' });
      const curSettings = await api('/api/settings');
      renderQQStatus(data.qqbotStatus || curSettings.data.qqbotStatus, curSettings.data.settings.notify.qqbot);
      toast(data.ok ? '已同步 QQ 单聊底部菜单（请重进聊天窗查看）' : `菜单同步未生效：${data.error}`);
    } catch (e) {
      toast(e.message);
    } finally {
      btn.disabled = false;
    }
  };

  refresh(true);
  setInterval(() => refresh(false), 30000);
})();
