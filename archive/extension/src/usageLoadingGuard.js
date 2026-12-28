/**
 * Antigravity Usage Popover Loading Guard & Smoke Probe
 *
 * 设计职责：
 * 1. 精准定位 Antigravity 网页的「Usage」浮层容器（兼顾 Light DOM 与开放 Shadow DOM），
 *    确保容器同时覆盖顶部标题栏（含右上角圆圈 loading）与下方额度行，避免只框住内容体而漏检。
 * 2. 通过与类名混淆无关的物理/语义特征识别弹窗内 loading 态：
 *    - CSS 无限动画（animationIterationCount === 'infinite'，排除一次性入场 fade/scale 动画）
 *    - Web Animations API（el.getAnimations() 中 running 且 iterations === Infinity）
 *    - SVG SMIL 无限动画（<animateTransform> / <animate>）
 *    - ARIA 语义态（aria-busy="true"、无 aria-valuenow 的 indeterminate progressbar、加载文案）
 * 3. 状态机等待弹窗从「刚打开（可能先吐旧缓存 + 转圈）」收敛至「loading 消失并渲染稳定」，
 *    并产出可供真机冒烟自检的诊断摘要（步骤、命中特征、耗时、前后数值变化、标题栏精简结构）。
 *
 * 产物契约样例（waitForUsageSettled 返回值）：
 *   {
 *     sawContainer: true,
 *     sawLoading: true,
 *     loadingFinished: true,
 *     timedOutLoading: false,
 *     loadingDurationMs: 2450,
 *     totalWaitMs: 2820,
 *     loadingSignature: "svg:css-infinite(spin)",
 *     initialQuotaText: "Weekly limit 71% left | 5h limit 76% left",
 *     finalQuotaText: "Weekly limit 70% left | 5h limit 74% left",
 *     quotaChanged: true,
 *     errorHint: "",
 *     headerDebug: "div.flex > [span\"Usage\", svg(16x16,anim=spin/infinite)]",
 *     steps: ["usage_popover_open", "loading_detected(svg:css-infinite(spin))", "loading_done(2450ms)"]
 *   }
 *
 * 隐性不变量：
 * - 本文件会通过 chrome.scripting.executeScript 注入普通页面上下文，严禁使用 ESM import/export 语法；
 *   挂载到 globalThis.__geminiUsageLoadingGuard，便于 contentCapture.js 与 Node 自动化测试共用同一源码。
 * - 等待轮询必须使用 setTimeout + Date.now()，绝不能依赖 requestAnimationFrame（后台标签页会被完全暂停）。
 */

((globalObj) => {
  const USAGE_ANCHOR_RE =
    /\b(?:weekly\s+limit(?:\s+remaining)?|5h\s+limit(?:\s+remaining)?|5-hour\s+limit(?:\s+remaining)?|five\s+hour\s+limit(?:\s+remaining)?|5-hour|five\s+hour)\b|(?:周额度|周上限|周限额|5小时额度|5h\s*额度)/i;
  // 严格按独立短行匹配额度标签（同时兼容 View Usage 弹窗的 "Weekly limit / 5h limit"
  // 与 Settings -> Models 面板的 "Weekly Limit Remaining / Five Hour Limit Remaining"），
  // 避免把聊天正文长句中提及的词误认作真实额度面板。
  const USAGE_ANCHOR_LINE_RE =
    /^(?:weekly\s+limit(?:\s+(?:remaining|left))?|5h\s+limit(?:\s+(?:remaining|left))?|5-hour\s+limit(?:\s+(?:remaining|left))?|five\s+hour\s+limit(?:\s+(?:remaining|left))?|周额度|周上限|周限额|5小时额度|5h\s*额度)(?:\s*[:：]?\s*\d{1,3}\s*%.*)?$/i;
  const USAGE_TITLE_LINE_RE =
    /^(?:usage|models|用量|额度|模型|manage\s+your\s+model\s+quota\s+and\s+credits\.?)$/i;
  const QUOTA_VALUE_LINE_RE =
    /^(?:\d{1,3}\s*%(?:\s*(?:left|remaining|used|available))?|(?:剩余|可用|已用|已使用)\s*\d{1,3}\s*%|.*(?:quota\s+reached|limit\s+reached|额度已用完|达到上限).*)$/i;
  const QUOTA_VALUE_RE = /\d{1,3}\s*%|quota\s+reached|limit\s+reached|额度已用完|达到上限/i;
  // 仅匹配整行或标签本身就是纯加载提示词，杜绝聊天正文里出现 "Loading" 一词被误判为转圈态。
  const LOADING_TEXT_STRICT_RE =
    /^(?:loading|refreshing|fetching|updating|加载中|刷新中|获取中)(?:\.{1,3}|…)?$/i;
  const LOADING_ARIA_RE = /\b(?:loading|spinner|refreshing|fetching|updating)\b|加载中|刷新中/i;
  const ERROR_UI_RE =
    /\b(?:failed\s+to\s+load|unable\s+to\s+(?:load|fetch|refresh)|error\s+loading|offline|disconnected|try\s+again|cached\s+data)\b|(?:加载失败|获取失败|刷新失败|网络异常|已离线|缓存数据)/i;
  const LOADING_CLASS_RE =
    /\b(?:animate-spin|spinner|loading-spinner|circular-progress|mdc-circular-progress|mat-mdc-progress-spinner|lucide-loader(?:-\w+)?)\b/i;

  // CSS 不变量：display:none 与 opacity:0 的子树在浏览器中绝无可见后代（即使后代为 position:fixed），
  // 因此遍历时可直接剪枝；但 0x0 宽高容器可能是 portal 锚点（如 display:contents 或 fixed 浮层挂载点），不可剪枝。
  function isSubtreeHidden(el, win) {
    if (!el || el.nodeType !== 1) return false;
    const style = win?.getComputedStyle?.(el);
    return Boolean(style && (style.display === 'none' || style.opacity === '0'));
  }

  function defaultIsVisible(el, win) {
    if (!el || typeof el.getBoundingClientRect !== 'function') return false;
    const style = win?.getComputedStyle?.(el);
    if (style && (style.display === 'none' || style.visibility === 'hidden' || style.opacity === '0')) {
      return false;
    }
    const rect = el.getBoundingClientRect();
    return rect.width > 0.5 && rect.height > 0.5;
  }

  function walkTree(root, visitor, maxNodes = 15000) {
    if (!root) return;
    const stack = [root];
    let visited = 0;
    while (stack.length > 0 && visited < maxNodes) {
      const node = stack.pop();
      if (!node) continue;
      visited += 1;
      if (visitor(node) === false) continue;
      if (node.shadowRoot) {
        stack.push(node.shadowRoot);
      }
      const children = node.children;
      if (children && children.length) {
        for (let i = children.length - 1; i >= 0; i -= 1) {
          stack.push(children[i]);
        }
      }
    }
  }

  function readElementText(el) {
    if (!el) return '';
    return String(el.innerText ?? el.textContent ?? '').trim();
  }

  function splitTrimmedLines(text) {
    return String(text || '')
      .split(/\r?\n/)
      .map((l) => l.trim())
      .filter(Boolean);
  }

  /**
   * 判断元素是否位于浮层/弹窗上下文中（fixed/absolute 定位、Radix/Floating UI portal 或 dialog/menu 角色），
   * 用于把真正的 View Usage 浮层弹窗与主聊天区的普通文档流消息块彻底区分开。
   */
  function isInOverlayLayer(el, win, body) {
    let cur = el;
    for (let depth = 0; depth < 6 && cur && cur !== body; depth += 1) {
      const role = String(cur.getAttribute?.('role') || '').toLowerCase();
      if (role === 'dialog' || role === 'menu' || role === 'listbox' || role === 'tooltip') {
        return true;
      }
      if (
        cur.getAttribute?.('data-radix-popper-content-wrapper') !== null ||
        cur.getAttribute?.('data-floating-ui-portal') !== null ||
        cur.getAttribute?.('data-state') === 'open'
      ) {
        return true;
      }
      const style = win?.getComputedStyle?.(cur);
      const pos = String(style?.position || '').toLowerCase();
      if (pos === 'fixed' || pos === 'absolute') {
        return true;
      }
      cur = cur.parentElement || (typeof cur.getRootNode === 'function' ? cur.getRootNode()?.host : null);
    }
    return false;
  }

  /**
   * 精准定位包含「Usage 标题栏 / Settings -> Models + 额度项」的最小可见浮层容器。
   * 关键约束：
   * 1. 仅接受独立短行命中的额度标签（"Weekly limit" / "Weekly Limit Remaining" / "Five Hour Limit Remaining" 等），
   *    绝不把讨论额度的聊天正文段落误认作弹窗。
   * 2. 在非 /settings 页面强制要求容器位于浮层定位层（fixed/absolute/dialog/menu），
   *    彻底隔离普通文档流的主对话区；同时允许 Settings -> Models 大号模态框（宽至 1150px）。
   * 3. 若先命中内层额度列表 body，会向上检查最多 3 层父容器，把同属弹窗卡片的顶部标题栏与右上角圆圈纳入。
   */
  function findUsageContainer(doc, win) {
    const body = doc?.body;
    if (!body) return null;
    const isSettingsPage = /\/settings/i.test(String(win?.location?.href || ''));

    const candidates = [];
    walkTree(body, (el) => {
      if (el.nodeType !== 1) return;
      if (isSubtreeHidden(el, win)) return false;
      if (!defaultIsVisible(el, win)) return;
      const text = readElementText(el);
      if (!text || text.length > 3200) return;

      const isViewUsageMenuItem = /^\s*(?:view\s+usage|查看用量|查看额度)\s*$/i.test(text);
      if (isViewUsageMenuItem) return;

      const rect = el.getBoundingClientRect();
      const maxWidth = 1150;
      if (rect.width < 140 || rect.width > maxWidth || rect.height < 60 || rect.height > 1050) return;

      const lines = splitTrimmedLines(text);
      const hasAnchorLine = lines.some((l) => l.length <= 48 && USAGE_ANCHOR_LINE_RE.test(l));
      const hasTitleLine = lines.some((l) => USAGE_TITLE_LINE_RE.test(l));
      const hasPctLine = lines.some((l) => l.length <= 48 && QUOTA_VALUE_LINE_RE.test(l));

      const overlay = isInOverlayLayer(el, win, body);
      if (!isSettingsPage && !overlay) return;

      // 无缓存首次打开时，浮层弹窗可能先只渲染独立标题行 "Usage" + 右上角转圈，尚无 Weekly/5h 行。
      // 注意仅对窄小浮层（width <= 520）且标题为 Usage/用量/额度 时启用，避免误中大号 Settings 左侧导航栏的 "Models"。
      const isUsageHeadingOnly = lines.some((l) => /^(?:usage|用量|额度)$/i.test(l));
      const hasTitleLoading =
        isUsageHeadingOnly &&
        rect.width <= 520 &&
        lines.length <= 4 &&
        text.length <= 120 &&
        Boolean(detectLoadingInContainer(el, win));
      if (!hasAnchorLine && !(isUsageHeadingOnly && hasPctLine) && !hasTitleLoading) return;

      const role = String(el.getAttribute?.('role') || '').toLowerCase();
      const isOverlayRole = role === 'dialog' || role === 'menu' || role === 'tooltip' || role === 'region';
      const hasMultipleAnchors = lines.filter((l) => l.length <= 48 && USAGE_ANCHOR_LINE_RE.test(l)).length >= 2;
      const score =
        (hasTitleLine && hasAnchorLine ? 1000 : 0) +
        (hasMultipleAnchors ? 350 : 0) +
        (hasAnchorLine && hasPctLine ? 300 : 0) +
        (hasTitleLoading ? 250 : 0) +
        (overlay ? 150 : 0) +
        (isOverlayRole ? 120 : 0);

      candidates.push({
        el,
        score,
        hasTitle: hasTitleLine,
        hasAnchor: hasAnchorLine,
        area: rect.width * rect.height,
      });
    });

    if (candidates.length === 0) return null;

    // 优先选同时包含标题与多条额度锚点且面积最小的卡片，避免误选整页容器或漏掉标题栏的内层 body。
    candidates.sort((a, b) => {
      if (a.score !== b.score) return b.score - a.score;
      return a.area - b.area;
    });

    let chosen = candidates[0].el;
    if (!candidates[0].hasTitle) {
      let cur = chosen.parentElement;
      for (let depth = 0; depth < 3 && cur && cur !== body; depth += 1) {
        const pRect = cur.getBoundingClientRect?.();
        const pText = readElementText(cur);
        const pLines = splitTrimmedLines(pText);
        if (
          pRect &&
          pRect.width <= 1150 &&
          pRect.height <= 1050 &&
          pText.length <= 3200 &&
          pLines.some((l) => USAGE_TITLE_LINE_RE.test(l))
        ) {
          chosen = cur;
          break;
        }
        cur = cur.parentElement;
      }
    }
    return chosen;
  }

  function hasInfiniteCssAnimation(style) {
    if (!style) return false;
    const animName = String(style.animationName || '').trim();
    if (!animName || animName === 'none') return false;
    const playState = String(style.animationPlayState || 'running').trim();
    if (playState === 'paused') return false;
    const iterRaw = String(style.animationIterationCount || '').trim();
    return iterRaw.split(',').some((part) => part.trim().toLowerCase() === 'infinite');
  }

  function hasInfiniteWebAnimation(el) {
    if (typeof el?.getAnimations !== 'function') return null;
    try {
      const anims = el.getAnimations();
      for (const anim of anims) {
        if (!anim || anim.playState === 'paused' || anim.playState === 'finished') continue;
        const timing = anim.effect?.getTiming?.();
        if (timing && timing.iterations === Infinity) {
          return anim.animationName || 'web-anim';
        }
      }
    } catch {
      // 忽略个别宿主环境下 getAnimations 异常
    }
    return null;
  }

  function getClassString(el) {
    if (!el) return '';
    if (typeof el.className === 'string') return el.className;
    if (typeof el.className?.baseVal === 'string') return el.className.baseVal;
    return String(el.getAttribute?.('class') || '');
  }

  /**
   * 检测弹窗容器内部是否存在正在进行的 loading 指示器。
   * 返回 null（当前无 loading）或命中对象 { kind, tag, desc }。
   */
  function detectLoadingInContainer(container, win) {
    if (!container) return null;
    let found = null;

    walkTree(
      container,
      (el) => {
        if (found) return false;
        if (el.nodeType !== 1) return;
        if (isSubtreeHidden(el, win)) return false;
        if (!defaultIsVisible(el, win)) return;

        const tag = String(el.tagName || '').toLowerCase();
        const role = String(el.getAttribute?.('role') || '').toLowerCase();
        const ariaBusy = String(el.getAttribute?.('aria-busy') || '').toLowerCase();
        const ariaLabel = String(el.getAttribute?.('aria-label') || el.getAttribute?.('title') || '').trim();
        const valNow = el.getAttribute?.('aria-valuenow');
        const cls = getClassString(el);
        const rect = el.getBoundingClientRect();
        const style = win?.getComputedStyle?.(el);

        // 1. 显式 ARIA 加载态（排除带有确定百分比 aria-valuenow 的静态进度条）
        if (ariaBusy === 'true') {
          found = { kind: 'aria-busy', tag, desc: `${tag}:aria-busy` };
          return false;
        }
        if (role === 'progressbar' && valNow === null) {
          found = { kind: 'indeterminate-progressbar', tag, desc: `${tag}:progressbar(indeterminate)` };
          return false;
        }
        if (ariaLabel && LOADING_ARIA_RE.test(ariaLabel) && !/\d{1,3}\s*%/.test(ariaLabel)) {
          found = { kind: 'aria-label', tag, desc: `${tag}:aria(${ariaLabel.slice(0, 24)})` };
          return false;
        }

        // 2. CSS 无限动画（精准命中转圈圆圈 / 骨架闪烁，排除一次性入场 fade-in）
        const isSmallIconOrBar =
          (rect.width <= 64 && rect.height <= 64) ||
          (rect.height <= 28 && !QUOTA_VALUE_RE.test(readElementText(el)));
        if (isSmallIconOrBar && hasInfiniteCssAnimation(style)) {
          const animName = String(style.animationName || 'anim').split(',')[0].trim().slice(0, 32);
          found = {
            kind: 'css-infinite',
            tag,
            desc: `${tag}:css-infinite(${animName})`,
          };
          return false;
        }

        // 3. Web Animations API 无限动画（适配 Framer Motion / JS animate 旋转）
        if (isSmallIconOrBar) {
          const waName = hasInfiniteWebAnimation(el);
          if (waName) {
            found = {
              kind: 'web-animation',
              tag,
              desc: `${tag}:web-anim(${String(waName).slice(0, 28)})`,
            };
            return false;
          }
        }

        // 4. SVG SMIL 无限动画（<animateTransform> / <animate>）
        if ((tag === 'animatetransform' || tag === 'animate') && el.getAttribute?.('repeatCount') === 'indefinite') {
          found = { kind: 'svg-smil', tag, desc: `svg:${tag}(indefinite)` };
          return false;
        }

        // 5. 常见语义 loading 类名（且不能包含百分比数值）
        if (cls && LOADING_CLASS_RE.test(cls) && !QUOTA_VALUE_RE.test(readElementText(el))) {
          const matchedCls = cls.match(LOADING_CLASS_RE)?.[0] || 'spinner';
          found = { kind: 'class-spinner', tag, desc: `${tag}:class(${matchedCls})` };
          return false;
        }

        // 6. 叶子节点的纯加载状态文案（整行仅含 "Loading..." / "加载中"，绝不匹配普通句子中的 Loading 词）
        if ((!el.children || el.children.length === 0) && rect.height <= 40) {
          const ownText = readElementText(el);
          if (ownText && ownText.length <= 20 && LOADING_TEXT_STRICT_RE.test(ownText)) {
            found = { kind: 'loading-text', tag, desc: `${tag}:text(${ownText})` };
            return false;
          }
        }
      },
      2000
    );

    return found;
  }

  /**
   * 提取弹窗顶部标题区与小图标元素的精简结构（不含邮箱或用户对话内容），
   * 用于真机冒烟自检：一旦未命中 loading，一眼即可确认右上角圆圈的实际 DOM 形态。
   */
  function inspectContainerHeader(container, win) {
    if (!container) return '';
    const tokens = [];
    const cRect = container.getBoundingClientRect?.();
    const topBandBottom = cRect ? cRect.top + Math.min(72, Math.max(44, cRect.height * 0.28)) : Infinity;

    walkTree(
      container,
      (el) => {
        if (tokens.length >= 10) return false;
        if (el.nodeType !== 1 || el === container) return;
        if (isSubtreeHidden(el, win)) return false;
        if (!defaultIsVisible(el, win)) return;

        const rect = el.getBoundingClientRect();
        if (rect.top > topBandBottom) return;

        const tag = String(el.tagName || '').toLowerCase();
        const role = String(el.getAttribute?.('role') || '').trim();
        const ariaLabel = String(el.getAttribute?.('aria-label') || '').trim();
        const cls = getClassString(el).trim().split(/\s+/).filter(Boolean).slice(0, 3).join('.');
        const style = win?.getComputedStyle?.(el);
        const animName = style && style.animationName && style.animationName !== 'none'
          ? `${style.animationName}/${style.animationIterationCount || '1'}`
          : '';
        const waCount = typeof el.getAnimations === 'function'
          ? (() => {
              try { return el.getAnimations().length; } catch { return 0; }
            })()
          : 0;

        const isInteresting =
          tag === 'svg' ||
          tag === 'button' ||
          tag === 'progress' ||
          Boolean(role) ||
          Boolean(ariaLabel) ||
          Boolean(animName) ||
          waCount > 0 ||
          (rect.width <= 36 && rect.height <= 36);

        if (!isInteresting) return;

        const attrs = [`${Math.round(rect.width)}x${Math.round(rect.height)}`];
        if (role) attrs.push(`role=${role}`);
        if (ariaLabel) attrs.push(`aria=${ariaLabel.slice(0, 20)}`);
        if (animName) attrs.push(`anim=${animName.slice(0, 32)}`);
        if (waCount > 0) attrs.push(`wa=${waCount}`);

        const label = cls ? `${tag}.${cls.slice(0, 36)}` : tag;
        tokens.push(`${label}(${attrs.join(',')})`);
      },
      400
    );

    return tokens.join(' | ').slice(0, 320);
  }

  /**
   * 提取弹窗内用于前后对比的精简额度指纹（只保留含 limit / % / Resets 的行）。
   */
  function extractQuotaFingerprint(container) {
    if (!container) return '';
    const lines = readElementText(container)
      .split(/\r?\n/)
      .map((l) => l.trim())
      .filter((l) => l && (USAGE_ANCHOR_RE.test(l) || QUOTA_VALUE_RE.test(l) || /^resets?\b|refresh\s+in\b/i.test(l)));
    return lines.join(' | ').slice(0, 240);
  }

  function detectErrorUiInContainer(container) {
    if (!container) return '';
    const text = readElementText(container);
    const match = text.match(ERROR_UI_RE);
    return match ? match[0] : '';
  }

  /**
   * 过滤出可能与额度刷新相关的业务请求（排除每 5s 心跳 ListInstances 与纯日志上报），
   * 用于判断刷新期间是否有在途或报错的 XHR/fetch 请求。
   */
  function classifyNetworkEvents(events) {
    const list = Array.isArray(events) ? events : [];
    const ignoredRe =
      /\/(?:ListInstances|RecordClientEvent|PollSignalingMessages|ListConversations)\b|play\.google\.com\/log/i;
    const relevant = [];
    const failed = [];
    const inFlight = [];

    for (const ev of list) {
      if (!ev || !ev.url) continue;
      if (ignoredRe.test(ev.url)) continue;
      relevant.push(ev);
      if (ev.inFlight) {
        inFlight.push(ev);
      } else if (ev.error || (typeof ev.status === 'number' && (ev.status === 0 || ev.status >= 400))) {
        failed.push(ev);
      }
    }

    return {
      totalCount: list.length,
      relevantCount: relevant.length,
      inFlightCount: inFlight.length,
      failedCount: failed.length,
      relevant: relevant.slice(-12),
      failed: failed.slice(-6),
    };
  }

  /**
   * 结合 DOM loading 状态机结果与网络观测结果，得出明确的新鲜度判定。
   */
  function evaluateUsageFreshness(probe, hasParsedQuota) {
    if (!probe?.sawContainer && !hasParsedQuota) {
      return {
        status: 'no_panel',
        fresh: false,
        reason: '未找到 Antigravity 额度面板',
      };
    }
    if (probe?.timedOutLoading) {
      return {
        status: 'stale_loading_timeout',
        fresh: false,
        reason: `额度面板 loading 超过 ${(probe.loadingDurationMs / 1000).toFixed(1)}s 未结束，当前页面仅为旧缓存`,
      };
    }
    if (probe?.closedWhileLoading) {
      return {
        status: 'stale_closed_loading',
        fresh: false,
        reason: '额度面板在 loading 未结束前关闭，无法确认最新数据',
      };
    }
    if (probe?.errorHint) {
      return {
        status: 'stale_error_ui',
        fresh: false,
        reason: `额度面板提示异常（${probe.errorHint}），当前可能为旧缓存`,
      };
    }
    const net = probe?.network;
    if (net && net.failedCount > 0) {
      const sample = net.failed[0];
      const shortPath = String(sample?.url || '').split('/').slice(-1)[0] || 'request';
      const detail = sample?.error ? sample.error : `HTTP ${sample?.status ?? 'err'}`;
      return {
        status: 'stale_rpc_failed',
        fresh: false,
        reason: `刷新请求失败（${shortPath}: ${detail}），页面可能回退旧缓存`,
      };
    }
    if (!hasParsedQuota) {
      return {
        status: 'no_data',
        fresh: false,
        reason: '额度面板已打开，但未读取到有效百分比',
      };
    }
    if (probe?.sawLoading && probe?.loadingFinished) {
      return {
        status: 'fresh',
        fresh: true,
        reason: `已确认 loading 结束（${probe.loadingDurationMs}ms，命中 ${probe.loadingSignature || 'spinner'}）`,
      };
    }
    return {
      status: 'fresh_no_spinner',
      fresh: true,
      reason: `面板已稳定（观察 ${probe?.totalWaitMs || 0}ms 内未检测到 loading 圆圈）`,
    };
  }

  /**
   * 等待 Usage 弹窗完成 loading 并稳定渲染。
   * 关键设计：
   * - 弹窗刚出现时先经历 initialObserveMs 最小观察期，防止在右上角圆圈首帧渲染前抢跑；
   * - 一旦观测到 loading，持续等待至其消失并保持 settleAfterDoneMs 连续静默（防闪烁）；
   * - 若等待超 loadingTimeoutMs 仍在 loading，明确标记 timedOutLoading = true，绝不伪装成功。
   */
  async function waitForUsageSettled({
    doc = globalObj.document,
    win = globalObj,
    sleep = (ms) => new Promise((r) => setTimeout(r, ms)),
    now = () => Date.now(),
    getNetworkEvents = null,
    getInFlightCount = null,
    initialObserveMs = 1000,
    loadingTimeoutMs = 15000,
    settleAfterDoneMs = 350,
    pollIntervalMs = 120,
  } = {}) {
    const startTs = now();
    const steps = [];
    let sawContainer = false;
    let sawLoading = false;
    let loadingFinished = false;
    let timedOutLoading = false;
    let closedWhileLoading = false;
    let loadingStartedAt = 0;
    let loadingDurationMs = 0;
    let loadingSignature = '';
    let quietSince = 0;
    let initialQuotaText = '';
    let finalQuotaText = '';
    let headerDebugOpen = '';
    let headerDebugFinal = '';
    let errorHint = '';

    while (true) {
      const elapsed = now() - startTs;
      const container = findUsageContainer(doc, win);
      const netSummary = typeof getNetworkEvents === 'function' ? classifyNetworkEvents(getNetworkEvents()) : null;
      const extInFlight = typeof getInFlightCount === 'function' ? Number(getInFlightCount() || 0) : 0;

      if (container) {
        if (!sawContainer) {
          sawContainer = true;
          steps.push('usage_popover_open');
          initialQuotaText = extractQuotaFingerprint(container);
          headerDebugOpen = inspectContainerHeader(container, win);
        }

        const hit = detectLoadingInContainer(container, win);
        if (hit) {
          if (!sawLoading) {
            sawLoading = true;
            loadingStartedAt = now();
            loadingSignature = hit.desc;
            steps.push(`loading_detected(${hit.desc})`);
          }
          quietSince = 0;
        } else if (sawLoading) {
          if (!quietSince) quietSince = now();
          if (now() - quietSince >= settleAfterDoneMs) {
            loadingFinished = true;
            loadingDurationMs = Math.max(0, quietSince - loadingStartedAt);
            steps.push(`loading_done(${loadingDurationMs}ms)`);
            finalQuotaText = extractQuotaFingerprint(container);
            headerDebugFinal = inspectContainerHeader(container, win);
            errorHint = detectErrorUiInContainer(container);
            break;
          }
        } else {
          // 尚未见到 loading：必须走完最小观察窗且当前没有在途业务请求，才认为无需继续等待
          const hasQuota = QUOTA_VALUE_RE.test(readElementText(container));
          const hasInFlightBiz = Boolean((netSummary && netSummary.inFlightCount > 0) || extInFlight > 0);
          if (elapsed >= initialObserveMs && !hasInFlightBiz && (hasQuota || elapsed >= Math.min(3500, loadingTimeoutMs))) {
            steps.push('loading_not_seen');
            finalQuotaText = extractQuotaFingerprint(container);
            headerDebugFinal = inspectContainerHeader(container, win);
            errorHint = detectErrorUiInContainer(container);
            break;
          }
        }

        finalQuotaText = extractQuotaFingerprint(container);
        headerDebugFinal = inspectContainerHeader(container, win);
        errorHint = detectErrorUiInContainer(container);
      } else if (sawContainer) {
        if (sawLoading && !loadingFinished) {
          closedWhileLoading = true;
          loadingDurationMs = Math.max(0, now() - loadingStartedAt);
          steps.push(`usage_popover_closed_loading(${loadingDurationMs}ms)`);
        } else {
          steps.push('usage_popover_closed');
        }
        break;
      } else if (elapsed >= Math.min(2500, loadingTimeoutMs)) {
        steps.push('usage_popover_missing');
        break;
      }

      if (elapsed >= loadingTimeoutMs) {
        if (sawLoading && !loadingFinished) {
          timedOutLoading = true;
          loadingDurationMs = Math.max(0, now() - loadingStartedAt);
          steps.push(`loading_timeout(${loadingDurationMs}ms)`);
        } else if (!sawContainer) {
          steps.push('usage_popover_timeout');
        } else {
          steps.push(`wait_timeout(${elapsed}ms)`);
        }
        break;
      }

      await sleep(pollIntervalMs);
    }

    const finalNet = typeof getNetworkEvents === 'function' ? classifyNetworkEvents(getNetworkEvents()) : null;
    const finalContainer = findUsageContainer(doc, win);
    const containerText = finalContainer ? readElementText(finalContainer) : '';
    const totalWaitMs = Math.max(0, now() - startTs);
    return {
      sawContainer,
      sawLoading,
      loadingFinished,
      timedOutLoading,
      closedWhileLoading,
      loadingDurationMs,
      totalWaitMs,
      loadingSignature,
      initialQuotaText,
      finalQuotaText,
      containerText,
      quotaChanged: Boolean(initialQuotaText && finalQuotaText && initialQuotaText !== finalQuotaText),
      errorHint,
      headerDebug: headerDebugOpen || headerDebugFinal,
      headerDebugFinal,
      network: finalNet,
      steps,
    };
  }

  globalObj.__geminiUsageLoadingGuard = {
    findUsageContainer,
    detectLoadingInContainer,
    inspectContainerHeader,
    extractQuotaFingerprint,
    detectErrorUiInContainer,
    classifyNetworkEvents,
    evaluateUsageFreshness,
    waitForUsageSettled,
  };
})(globalThis);
