/**
 * Smart On-Demand & Background Page Signal Collector
 *
 * 设计职责：
 * 1. 自动识别 Antigravity 网页端的多级隐藏弹窗结构：
 *    先点击底部模型选择器（如 "Gemini Neon High"），再悬停/点击 "View Usage"，
 *    等二级 Usage 弹窗渲染出 "Weekly limit" 与 "5h limit" 后一次性提取完整双额度。
 * 2. 遍历常规 DOM 与开放 Shadow DOM，并补充读取 progressbar / aria-valuenow 控件，
 *    避免因 Web Components 或图形进度条导致纯 innerText 漏采。
 * 3. 在 Google Flow / Labs 页面若未见积分，尝试点开右上角/左下角头像或积分面板。
 * 4. 采集完毕后自动用 Escape 关闭临时点开的弹窗，不破坏用户当前页面状态。
 * 5. 不读取 Cookie/Token，不驻留后台监听。
 */

(async () => {
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

  function isVisible(el) {
    if (!el || typeof el.getBoundingClientRect !== 'function') return false;
    const style = window.getComputedStyle(el);
    if (!style || style.display === 'none' || style.visibility === 'hidden' || style.opacity === '0') {
      return false;
    }
    const rect = el.getBoundingClientRect();
    return rect.width > 1 && rect.height > 1;
  }

  // Traverse both light DOM and open shadow roots (Google Lit/Material Web apps).
  function walkElements(root, visitor) {
    if (!root) return;
    const stack = [root];
    let visited = 0;
    while (stack.length > 0 && visited < 15000) {
      const node = stack.pop();
      if (!node) continue;
      visited += 1;
      visitor(node);
      if (node.shadowRoot) {
        stack.push(node.shadowRoot);
      }
      const children = node.children;
      if (children) {
        for (let i = children.length - 1; i >= 0; i -= 1) {
          stack.push(children[i]);
        }
      }
    }
  }

  function collectDeepText() {
    const chunks = [];
    const seen = new Set();

    const addText = (raw) => {
      const s = String(raw || '').trim();
      if (!s || seen.has(s)) return;
      seen.add(s);
      chunks.push(s);
    };

    // Main document visible text first (preserves natural reading order).
    const bodyText = document.body?.innerText || '';
    if (bodyText) {
      chunks.push(bodyText);
      seen.add(bodyText.trim());
    }

    // Append text from open shadow roots or portal overlays not captured in body.innerText.
    walkElements(document.body, (el) => {
      if (el.shadowRoot) {
        const srText = (el.shadowRoot.textContent || '').replace(/[ \t]+/g, ' ').trim();
        if (srText && !bodyText.includes(srText.slice(0, 60))) {
          addText(srText);
        }
      }
    });

    return chunks.join('\n').slice(0, 50000);
  }

  function collectWidgets() {
    const widgets = [];
    const seen = new Set();
    walkElements(document.body, (el) => {
      if (el.nodeType !== 1) return;
      const role = el.getAttribute?.('role') || '';
      const tag = el.tagName?.toLowerCase() || '';
      const valNow = el.getAttribute?.('aria-valuenow');
      if (role !== 'progressbar' && tag !== 'progress' && valNow === null) return;
      if (!isVisible(el)) return;

      const valueNow = valNow !== null ? Number(valNow) : Number(el.getAttribute?.('value'));
      const valueMax = Number(el.getAttribute?.('aria-valuemax') || el.getAttribute?.('max') || 100);
      const pct = Number.isFinite(valueNow) && Number.isFinite(valueMax) && valueMax > 0
        ? Math.round((valueNow / valueMax) * 100)
        : null;
      const ariaLabel = (el.getAttribute?.('aria-label') || '').trim();
      const context = (el.closest?.('[role="region"], [role="dialog"], section, li, article, div')?.innerText || '')
        .replace(/\s+/g, ' ')
        .trim()
        .slice(0, 180);

      const key = `${ariaLabel}|${pct}|${context.slice(0, 60)}`;
      if (seen.has(key)) return;
      seen.add(key);
      widgets.push({ ariaLabel, valueNow, valueMax, pct, context });
    });
    return widgets.slice(0, 40);
  }

  function collectAccountHints() {
    const accountHints = [];
    const selectors = [
      'a[aria-label*="@"]',
      'button[aria-label*="@"]',
      'img[alt*="@"]',
      '[title*="@"]',
      'a[aria-label*="Google Account"]',
      'button[aria-label*="Google Account"]',
      'a[aria-label*="Google 账号"]',
      'button[aria-label*="Google 账号"]',
      'a[aria-label*="Google 帐号"]',
      'button[aria-label*="Google 帐号"]',
    ];

    const seen = new Set();
    const pushHint = (val) => {
      const trimmed = String(val || '').trim();
      if (trimmed && !seen.has(trimmed)) {
        seen.add(trimmed);
        accountHints.push(trimmed);
      }
    };

    for (const sel of selectors) {
      document.querySelectorAll(sel).forEach((el) => {
        pushHint(el.getAttribute('aria-label') || el.getAttribute('title') || el.getAttribute('alt') || '');
      });
    }

    // Also scan shadow roots for email-bearing aria-labels/titles
    walkElements(document.body, (el) => {
      if (el.nodeType !== 1 || !el.getAttribute) return;
      const al = el.getAttribute('aria-label') || '';
      if (al.includes('@') || /Google Account|Google 账/i.test(al)) pushHint(al);
    });

    return accountHints;
  }

  function hasAntigravityUsageText(text) {
    return (
      /\b(?:weekly\s+limit|5h\s+limit|5-hour|five\s+hour)\b/i.test(text) ||
      /(?:周额度|周上限|周限额|5小时额度|5h\s*额度)/i.test(text) ||
      (/usage/i.test(text) && /\d{1,3}\s*%\s*(?:left|remaining|used)/i.test(text))
    );
  }

  function hasCreditsText(text) {
    return (
      /\d[\d,]*\s*(?:\/\s*\d[\d,]*\s*)?(?:monthly\s+)?(?:ai\s+)?(?:credits?|积分|点数)/i.test(text) ||
      /(?:剩余|可用|当前)[^\n]{0,12}\d[\d,]*[^\n]{0,10}(?:积分|点数)/i.test(text) ||
      /(?:AI\s*)?(?:积分|点数)(?:余额|剩余)?[\s:：\n]{1,6}\d[\d,]*/i.test(text)
    );
  }

  function fireClick(el) {
    const rect = el.getBoundingClientRect();
    const cx = rect.left + rect.width / 2;
    const cy = rect.top + rect.height / 2;
    const opts = { bubbles: true, cancelable: true, view: window, clientX: cx, clientY: cy };
    el.dispatchEvent(new PointerEvent('pointerdown', opts));
    el.dispatchEvent(new MouseEvent('mousedown', opts));
    el.dispatchEvent(new PointerEvent('pointerup', opts));
    el.dispatchEvent(new MouseEvent('mouseup', opts));
    el.click();
  }

  function fireHover(el) {
    const rect = el.getBoundingClientRect();
    const cx = rect.left + rect.width / 2;
    const cy = rect.top + rect.height / 2;
    const opts = { bubbles: true, cancelable: true, view: window, clientX: cx, clientY: cy };
    el.dispatchEvent(new PointerEvent('pointerover', opts));
    el.dispatchEvent(new PointerEvent('pointerenter', { ...opts, bubbles: false }));
    el.dispatchEvent(new MouseEvent('mouseover', opts));
    el.dispatchEvent(new MouseEvent('mouseenter', { ...opts, bubbles: false }));
    el.dispatchEvent(new PointerEvent('pointermove', opts));
  }

  function findClickableByText(regex, { preferBottom = false, preferMainArea = false, allowPointerDiv = false, maxTextLen = 60 } = {}) {
    const candidates = [];
    walkElements(document.body, (el) => {
      if (el.nodeType !== 1) return;
      const tag = el.tagName.toLowerCase();
      const role = (el.getAttribute('role') || '').toLowerCase();
      let clickable =
        tag === 'button' ||
        tag === 'a' ||
        role === 'button' ||
        role === 'menuitem' ||
        role === 'tab' ||
        role === 'option' ||
        el.hasAttribute('aria-haspopup') ||
        el.tabIndex >= 0;
      if (!clickable && allowPointerDiv && (tag === 'div' || tag === 'span' || tag === 'li')) {
        clickable = window.getComputedStyle(el).cursor === 'pointer';
      }
      if (!clickable || !isVisible(el)) return;

      const label = (el.innerText || el.getAttribute('aria-label') || el.getAttribute('title') || '')
        .replace(/\s+/g, ' ')
        .trim();
      if (!label || label.length > maxTextLen) return;
      if (!regex.test(label)) return;

      const rect = el.getBoundingClientRect();
      candidates.push({ el, label, top: rect.top, left: rect.left, area: rect.width * rect.height });
    });

    if (candidates.length === 0) return null;
    candidates.sort((a, b) => {
      if (preferMainArea) {
        const aMain = a.left > 180 ? 1 : 0;
        const bMain = b.left > 180 ? 1 : 0;
        if (aMain !== bMain) return bMain - aMain;
      }
      if (preferBottom && Math.abs(a.top - b.top) > 40) return b.top - a.top;
      return a.area - b.area;
    });
    return candidates[0].el;
  }

  async function waitUntil(predicate, timeoutMs = 1800, intervalMs = 100) {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      if (predicate()) return true;
      await sleep(intervalMs);
    }
    return predicate();
  }

  const url = window.location.href;
  const title = document.title || '';
  const isAntigravity = /antigravity\.google/i.test(url) || /antigravity/i.test(title);
  const isFlowOrLabs = /flow\.google|labs\.google/i.test(url);
  const isGoogleOne = /one\.google\.com/i.test(url);
  const captureSteps = [];
  const guard = globalThis.__geminiUsageLoadingGuard || null;
  let openedPopovers = false;
  let usageProbe = null;

  const perfBaseline = (() => {
    try {
      return performance.getEntriesByType('resource').length;
    } catch {
      return 0;
    }
  })();

  function collectPerfNetworkDelta() {
    try {
      return performance
        .getEntriesByType('resource')
        .slice(perfBaseline)
        .filter((e) => e.initiatorType === 'xmlhttprequest' || e.initiatorType === 'fetch')
        .map((e) => ({
          url: String(e.name || '').split('?')[0],
          type: e.initiatorType,
          durMs: Math.round(e.duration || 0),
          status: typeof e.responseStatus === 'number' ? e.responseStatus : undefined,
          inFlight: false,
        }));
    } catch {
      return [];
    }
  }

  // 关键不变量：存在 usageLoadingGuard 时只认真正的浮层 Usage 弹窗容器，
  // 绝不扫描整页 body 文本，避免把 Antigravity 聊天记录里提到的 "Weekly limit / 5h limit" 误认作弹窗已打开。
  function hasUsageSurfaceOpen() {
    if (guard) return Boolean(guard.findUsageContainer(document, window));
    return hasAntigravityUsageText(collectDeepText());
  }

  const findModelSelector = () =>
    findClickableByText(
      /^[^a-zA-Z0-9\u4e00-\u9fa5]{0,4}(?:Gemini\s+(?:Neon|Carbon|Helium|Hydrogen|Pro|Flash|Ultra|\d|[A-Z][\w.-]{1,16})|Claude\s+(?:Opus|Sonnet|Haiku|\d|[A-Z][\w.-]{1,16})|Orchestrator|GPT[\w .-]*|Model\b)/i,
      { preferBottom: true, preferMainArea: true, allowPointerDiv: true, maxTextLen: 56 }
    );
  const findSettingsBtn = () =>
    findClickableByText(/^(?:settings|设置)$/i, { preferBottom: true, allowPointerDiv: true, maxTextLen: 24 });
  const findProfileBtn = () =>
    findClickableByText(/(?:google\s+account|profile|credits?|积分|点数|账号|帐号)/i, { maxTextLen: 80 });

  // Background tabs (active: false) are throttled by Chrome; wait for SPA hydration before giving up on skeleton DOM.
  if (isAntigravity && !hasUsageSurfaceOpen() && !findModelSelector() && !findSettingsBtn()) {
    captureSteps.push('wait_agy_hydrate');
    await waitUntil(
      () => hasUsageSurfaceOpen() || Boolean(findModelSelector()) || Boolean(findSettingsBtn()),
      10000,
      200
    );
  }

  // Interactive multi-popover capture for Antigravity Web (Model menu -> View Usage submenu)
  let openedViaHoverOnly = false;
  let lastViewUsageEl = null;
  if (isAntigravity && !hasUsageSurfaceOpen()) {
    // Path 1: Click Model selector button in chat composer -> hover/click "View Usage"
    const modelBtn = findModelSelector();
    if (modelBtn) {
      captureSteps.push('click_model_selector');
      fireClick(modelBtn);
      openedPopovers = true;

      const findViewUsage = () =>
        findClickableByText(/^(?:view\s+usage|查看用量|查看额度|usage)$/i, { allowPointerDiv: true, maxTextLen: 32 });
      const foundViewUsage = await waitUntil(() => Boolean(findViewUsage()), 2200);

      if (foundViewUsage) {
        const viewUsageEl = findViewUsage();
        lastViewUsageEl = viewUsageEl;
        if (viewUsageEl) {
          captureSteps.push('hover_view_usage');
          fireHover(viewUsageEl);
          viewUsageEl.focus?.();
          const openedByHover = await waitUntil(() => hasUsageSurfaceOpen(), 550);
          if (openedByHover) {
            openedViaHoverOnly = true;
          } else {
            captureSteps.push('click_view_usage');
            fireClick(viewUsageEl);
            await waitUntil(() => hasUsageSurfaceOpen(), 2500);
          }
        }
      }
    }

    // Path 2 fallback: Open Settings -> Models / Usage panel if Path 1 didn't reveal usage
    // （当账号无远程实例且未打开会话时，页面没有底部模型选择器，但左下角 Settings -> Models 始终展示完整双额度）
    if (!hasUsageSurfaceOpen()) {
      if (openedPopovers) {
        document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', code: 'Escape', bubbles: true }));
        await sleep(150);
      }
      const settingsBtn = findSettingsBtn();
      if (settingsBtn) {
        captureSteps.push('click_settings');
        fireClick(settingsBtn);
        openedPopovers = true;
        const findUsageTab = () =>
          findClickableByText(/^(?:models(?:\s*&\s*usage)?|usage|用量|模型|额度)$/i, { allowPointerDiv: true, maxTextLen: 32 });
        const foundTab = await waitUntil(() => hasUsageSurfaceOpen() || Boolean(findUsageTab()), 2500);
        if (foundTab && !hasUsageSurfaceOpen()) {
          const usageTab = findUsageTab();
          if (usageTab) {
            captureSteps.push('click_usage_tab');
            fireClick(usageTab);
            await waitUntil(() => hasUsageSurfaceOpen(), 3000);
          }
        }
      }
    }
  }

  // Wait for Antigravity Usage popover loading indicator (top-right spinner) to settle before reading DOM,
  // even when the popover was already open before capture started.
  if (isAntigravity && guard) {
    const readInFlightCount = () => Number(document.documentElement?.dataset?.agyNetInflight || 0);
    usageProbe = await guard.waitForUsageSettled({
      doc: document,
      win: window,
      sleep,
      getInFlightCount: readInFlightCount,
      initialObserveMs: 1000,
      loadingTimeoutMs: 15000,
      settleAfterDoneMs: 350,
      pollIntervalMs: 120,
    });

    // If a hover-only submenu auto-dismissed while still loading, re-open via click and wait again.
    if (usageProbe.closedWhileLoading && openedViaHoverOnly && lastViewUsageEl && isVisible(lastViewUsageEl)) {
      captureSteps.push('retry_click_view_usage');
      fireClick(lastViewUsageEl);
      await waitUntil(() => hasUsageSurfaceOpen(), 2200);
      usageProbe = await guard.waitForUsageSettled({
        doc: document,
        win: window,
        sleep,
        getInFlightCount: readInFlightCount,
        initialObserveMs: 1000,
        loadingTimeoutMs: 15000,
        settleAfterDoneMs: 350,
        pollIntervalMs: 120,
      });
    }

    if (Array.isArray(usageProbe.steps) && usageProbe.steps.length > 0) {
      captureSteps.push(...usageProbe.steps);
    }
  }

  // Wait briefly for Google One / Flow credits widget to finish hydrating in background tabs
  if ((isFlowOrLabs || isGoogleOne) && !hasCreditsText(collectDeepText())) {
    captureSteps.push('wait_credits_hydrate');
    await waitUntil(() => hasCreditsText(collectDeepText()) || (isFlowOrLabs && Boolean(findProfileBtn())), 5000, 200);
  }

  // Interactive profile panel capture for Flow / Labs if credits aren't visible yet
  if (isFlowOrLabs && !hasCreditsText(collectDeepText())) {
    const profileBtn = findProfileBtn();
    if (profileBtn) {
      captureSteps.push('click_profile_panel');
      fireClick(profileBtn);
      openedPopovers = true;
      await waitUntil(() => hasCreditsText(collectDeepText()), 1800);
    }
  }

  const text = collectDeepText();
  const usageText = usageProbe?.containerText || '';
  const widgets = collectWidgets();
  const accountHints = collectAccountHints();
  const perfNetworkEvents = isAntigravity ? collectPerfNetworkDelta() : [];

  // Cleanly dismiss any popovers we opened so active user tabs are left tidy
  if (openedPopovers) {
    for (let i = 0; i < 2; i += 1) {
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', code: 'Escape', bubbles: true }));
      await sleep(80);
    }
  }

  return {
    url,
    title,
    text,
    usageText,
    accountHints,
    widgets,
    captureSteps,
    usageProbe,
    perfNetworkEvents,
  };
})();
