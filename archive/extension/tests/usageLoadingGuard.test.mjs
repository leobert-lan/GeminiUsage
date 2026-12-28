import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

import { evaluateUsageFreshness, parseGooglePageSnapshot } from '../src/pageParser.js';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const guardSource = fs.readFileSync(path.join(__dirname, '../src/usageLoadingGuard.js'), 'utf8');

function loadGuard() {
  const sandbox = { globalThis: {} };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(guardSource, sandbox, { filename: 'usageLoadingGuard.js' });
  return sandbox.__geminiUsageLoadingGuard;
}

function makeEl({
  tagName = 'div',
  text = '',
  className = '',
  attrs = {},
  rect = { top: 0, left: 0, width: 320, height: 260 },
  style = {},
  animations = [],
  children = [],
  shadowRoot = null,
} = {}) {
  const el = {
    nodeType: 1,
    tagName: tagName.toUpperCase(),
    className,
    _attrs: { ...attrs },
    _rect: { ...rect },
    _style: {
      display: 'block',
      visibility: 'visible',
      opacity: '1',
      animationName: 'none',
      animationIterationCount: '1',
      animationPlayState: 'running',
      ...style,
    },
    _animations: animations,
    _ownText: text,
    children: [],
    parentElement: null,
    shadowRoot,
    getAttribute(name) {
      return Object.prototype.hasOwnProperty.call(this._attrs, name) ? this._attrs[name] : null;
    },
    getBoundingClientRect() {
      return this._rect;
    },
    getAnimations() {
      return this._animations;
    },
    get innerText() {
      const parts = [];
      if (this._ownText) parts.push(this._ownText);
      for (const c of this.children) {
        if (c._style.display === 'none' || c._style.visibility === 'hidden') continue;
        const ct = c.innerText;
        if (ct) parts.push(ct);
      }
      if (this.shadowRoot) {
        for (const c of this.shadowRoot.children || []) {
          const ct = c.innerText;
          if (ct) parts.push(ct);
        }
      }
      return parts.join('\n');
    },
    get textContent() {
      return this.innerText;
    },
  };

  for (const child of children) {
    child.parentElement = el;
    el.children.push(child);
  }
  return el;
}

function makeEnv(rootChildren) {
  const body = makeEl({
    tagName: 'body',
    rect: { top: 0, left: 0, width: 1280, height: 800 },
    children: rootChildren,
  });
  const doc = { body };
  const win = {
    getComputedStyle(el) {
      return el._style;
    },
  };
  return { doc, win };
}

function makeFakeClock() {
  let current = 0;
  return {
    now: () => current,
    sleep: async (ms) => {
      current += ms;
    },
    advanceTo: (ms) => {
      current = ms;
    },
  };
}

test('smoke: catches top-right CSS infinite spinner on sibling header, ignores one-shot fade-in & static green rings, waits until fresh quota renders', async () => {
  const guard = loadGuard();
  const spinnerSvg = makeEl({
    tagName: 'svg',
    rect: { top: 12, left: 290, width: 16, height: 16 },
    style: { animationName: 'spin', animationIterationCount: 'infinite' },
  });
  const header = makeEl({
    tagName: 'div',
    rect: { top: 8, left: 10, width: 300, height: 28 },
    children: [
      makeEl({ tagName: 'span', text: 'Usage', rect: { top: 10, left: 12, width: 50, height: 20 } }),
      spinnerSvg,
    ],
  });
  const weeklyText = makeEl({
    tagName: 'div',
    text: 'Weekly limit\n71% left\nResets in 2d 15h',
    rect: { top: 60, left: 12, width: 240, height: 40 },
  });
  const staticGreenRing = makeEl({
    tagName: 'svg',
    rect: { top: 64, left: 286, width: 18, height: 18 },
    style: { animationName: 'none', animationIterationCount: '1' },
  });
  const fiveHourText = makeEl({
    tagName: 'div',
    text: '5h limit\n76% left\nResets in 4h 1m',
    rect: { top: 110, left: 12, width: 240, height: 40 },
  });
  // Inner body contains Weekly/5h limit WITHOUT the "Usage" header
  const bodyBox = makeEl({
    tagName: 'div',
    rect: { top: 44, left: 10, width: 300, height: 180 },
    children: [
      makeEl({ tagName: 'div', text: 'Gemini Models', rect: { top: 44, left: 12, width: 150, height: 18 } }),
      weeklyText,
      staticGreenRing,
      fiveHourText,
    ],
  });
  // Outer popover card has a one-shot entrance fade-in animation (must NOT be treated as spinner)
  const popover = makeEl({
    tagName: 'div',
    attrs: { role: 'dialog' },
    rect: { top: 0, left: 0, width: 320, height: 240 },
    style: { animationName: 'fadeIn', animationIterationCount: '1' },
    children: [header, bodyBox],
  });

  const { doc, win } = makeEnv([popover]);

  // Verify container selection picks the outer popover containing both header & limits
  const container = guard.findUsageContainer(doc, win);
  assert.equal(container, popover);

  const clock = makeFakeClock();
  const sleepWithMutation = async (ms) => {
    await clock.sleep(ms);
    if (clock.now() >= 600 && spinnerSvg._style.display !== 'none') {
      // Simulate loading finishing and fresh numbers arriving from backend
      spinnerSvg._style.display = 'none';
      weeklyText._ownText = 'Weekly limit\n68% left\nResets in 2d 14h';
      fiveHourText._ownText = '5h limit\n70% left\nResets in 3h 59m';
    }
  };

  const probe = await guard.waitForUsageSettled({
    doc,
    win,
    now: clock.now,
    sleep: sleepWithMutation,
    initialObserveMs: 300,
    loadingTimeoutMs: 5000,
    settleAfterDoneMs: 240,
    pollIntervalMs: 100,
  });

  assert.equal(probe.sawContainer, true);
  assert.equal(probe.sawLoading, true);
  assert.equal(probe.loadingFinished, true);
  assert.equal(probe.timedOutLoading, false);
  assert.equal(probe.loadingSignature, 'svg:css-infinite(spin)');
  assert.equal(probe.quotaChanged, true);
  assert.match(probe.initialQuotaText, /71% left/);
  assert.match(probe.finalQuotaText, /68% left/);
  assert.ok(probe.steps.some((s) => s.startsWith('loading_detected(')));
  assert.ok(probe.steps.some((s) => s.startsWith('loading_done(')));

  const parsed = parseGooglePageSnapshot({
    url: 'https://antigravity.google.com',
    title: 'Antigravity',
    text: popover.innerText,
    usageProbe: probe,
  });
  assert.equal(parsed.codingQuota.weeklyRemainingPct, 68);
  assert.equal(parsed.codingQuota.remainingPct, 70);
  assert.equal(parsed.usageFreshness.fresh, true);
  assert.equal(parsed.usageFreshness.status, 'fresh');
});

test('smoke: detects Web Animations API infinite spinner even when CSS animationName is none', async () => {
  const guard = loadGuard();
  const waAnim = {
    playState: 'running',
    animationName: 'rotate360',
    effect: { getTiming: () => ({ iterations: Infinity }) },
  };
  const spinner = makeEl({
    tagName: 'svg',
    rect: { top: 10, left: 280, width: 16, height: 16 },
    style: { animationName: 'none' },
    animations: [waAnim],
  });
  const popover = makeEl({
    tagName: 'div',
    attrs: { role: 'dialog' },
    rect: { top: 0, left: 0, width: 320, height: 220 },
    style: { position: 'fixed' },
    children: [
      makeEl({ tagName: 'span', text: 'Usage', rect: { top: 10, left: 10, width: 50, height: 20 } }),
      spinner,
      makeEl({ tagName: 'div', text: 'Weekly limit\n80% left\n5h limit\n90% left', rect: { top: 50, left: 10, width: 260, height: 100 } }),
    ],
  });

  const { doc, win } = makeEnv([popover]);
  const clock = makeFakeClock();
  const probe = await guard.waitForUsageSettled({
    doc,
    win,
    now: clock.now,
    sleep: async (ms) => {
      await clock.sleep(ms);
      if (clock.now() >= 400) waAnim.playState = 'finished';
    },
    initialObserveMs: 300,
    loadingTimeoutMs: 4000,
    settleAfterDoneMs: 200,
    pollIntervalMs: 100,
  });

  assert.equal(probe.sawLoading, true);
  assert.equal(probe.loadingFinished, true);
  assert.equal(probe.loadingSignature, 'svg:web-anim(rotate360)');
});

test('smoke: handles cold-start popover with Usage title + spinner before quota rows mount', async () => {
  const guard = loadGuard();
  const spinner = makeEl({
    tagName: 'div',
    attrs: { role: 'progressbar' },
    rect: { top: 10, left: 280, width: 16, height: 16 },
  });
  const bodySlot = makeEl({
    tagName: 'div',
    text: '',
    rect: { top: 44, left: 10, width: 280, height: 90 },
  });
  const popover = makeEl({
    tagName: 'div',
    attrs: { role: 'dialog' },
    rect: { top: 0, left: 0, width: 320, height: 180 },
    children: [
      makeEl({ tagName: 'span', text: 'Usage', rect: { top: 10, left: 10, width: 60, height: 20 } }),
      spinner,
      bodySlot,
    ],
  });

  const { doc, win } = makeEnv([popover]);
  const clock = makeFakeClock();
  const probe = await guard.waitForUsageSettled({
    doc,
    win,
    now: clock.now,
    sleep: async (ms) => {
      await clock.sleep(ms);
      if (clock.now() >= 500) {
        spinner._style.display = 'none';
        bodySlot._ownText = 'Gemini Models\nWeekly limit\n95% left\n5h limit\n100% left';
      }
    },
    initialObserveMs: 300,
    loadingTimeoutMs: 4000,
    settleAfterDoneMs: 200,
    pollIntervalMs: 100,
  });

  assert.equal(probe.sawContainer, true);
  assert.equal(probe.sawLoading, true);
  assert.equal(probe.loadingFinished, true);
  assert.match(probe.finalQuotaText, /95% left/);
});

test('smoke: flags stale_loading_timeout when spinner never finishes and page keeps showing cached numbers', async () => {
  const guard = loadGuard();
  const spinner = makeEl({
    tagName: 'svg',
    rect: { top: 10, left: 280, width: 16, height: 16 },
    style: { animationName: 'spin', animationIterationCount: 'infinite' },
  });
  const popover = makeEl({
    tagName: 'div',
    attrs: { role: 'dialog' },
    rect: { top: 0, left: 0, width: 320, height: 220 },
    style: { position: 'fixed' },
    children: [
      makeEl({ tagName: 'span', text: 'Usage', rect: { top: 10, left: 10, width: 50, height: 20 } }),
      spinner,
      makeEl({ tagName: 'div', text: 'Weekly limit\n71% left\n5h limit\n76% left', rect: { top: 50, left: 10, width: 260, height: 100 } }),
    ],
  });

  const { doc, win } = makeEnv([popover]);
  const clock = makeFakeClock();
  const probe = await guard.waitForUsageSettled({
    doc,
    win,
    now: clock.now,
    sleep: clock.sleep,
    initialObserveMs: 300,
    loadingTimeoutMs: 1200,
    settleAfterDoneMs: 200,
    pollIntervalMs: 100,
  });

  assert.equal(probe.sawLoading, true);
  assert.equal(probe.loadingFinished, false);
  assert.equal(probe.timedOutLoading, true);

  const freshness = evaluateUsageFreshness(probe, { remainingPct: 76, weeklyRemainingPct: 71, models: [] });
  assert.equal(freshness.fresh, false);
  assert.equal(freshness.status, 'stale_loading_timeout');
});

test('smoke: flags stale_rpc_failed when spinner disappears but a non-heartbeat RPC returned HTTP 500', () => {
  const parsed = parseGooglePageSnapshot({
    url: 'https://antigravity.google.com',
    title: 'Antigravity',
    text: 'Usage\nGemini Models\nWeekly limit\n71% left\n5h limit\n76% left',
    usageProbe: {
      sawContainer: true,
      sawLoading: true,
      loadingFinished: true,
      timedOutLoading: false,
      loadingDurationMs: 1800,
      totalWaitMs: 2150,
      loadingSignature: 'svg:css-infinite(spin)',
      steps: ['usage_popover_open', 'loading_detected(svg:css-infinite(spin))', 'loading_done(1800ms)'],
    },
    networkEvents: [
      {
        url: 'https://antigravity.google.com/$rpc/devtools_jetski_boq_api_proto.ApiService/ListInstances',
        type: 'xhr',
        status: 200,
        durMs: 320,
        inFlight: false,
      },
      {
        url: 'https://antigravity.google.com/$rpc/devtools_jetski_boq_api_proto.ApiService/ProxyCommand',
        type: 'xhr',
        status: 500,
        durMs: 1750,
        inFlight: false,
      },
    ],
  });

  assert.equal(parsed.usageProbe.network.totalCount, 2);
  assert.equal(parsed.usageProbe.network.relevantCount, 1);
  assert.equal(parsed.usageProbe.network.failedCount, 1);
  assert.equal(parsed.usageFreshness.fresh, false);
  assert.equal(parsed.usageFreshness.status, 'stale_rpc_failed');
  assert.match(parsed.usageFreshness.reason, /ProxyCommand.*HTTP 500/);
});

test('smoke: flags stale_closed_loading when popover disappears before loading completes', async () => {
  const guard = loadGuard();
  const spinner = makeEl({
    tagName: 'svg',
    rect: { top: 10, left: 280, width: 16, height: 16 },
    style: { animationName: 'spin', animationIterationCount: 'infinite' },
  });
  const popover = makeEl({
    tagName: 'div',
    attrs: { role: 'dialog' },
    rect: { top: 0, left: 0, width: 320, height: 220 },
    style: { position: 'fixed' },
    children: [
      makeEl({ tagName: 'span', text: 'Usage', rect: { top: 10, left: 10, width: 50, height: 20 } }),
      spinner,
      makeEl({ tagName: 'div', text: 'Weekly limit\n71% left\n5h limit\n76% left', rect: { top: 50, left: 10, width: 260, height: 100 } }),
    ],
  });

  const { doc, win } = makeEnv([popover]);
  const clock = makeFakeClock();
  const probe = await guard.waitForUsageSettled({
    doc,
    win,
    now: clock.now,
    sleep: async (ms) => {
      await clock.sleep(ms);
      if (clock.now() >= 300) popover._style.display = 'none';
    },
    initialObserveMs: 300,
    loadingTimeoutMs: 4000,
    settleAfterDoneMs: 200,
    pollIntervalMs: 100,
  });

  assert.equal(probe.closedWhileLoading, true);
  const freshness = evaluateUsageFreshness(probe, { remainingPct: 76, weeklyRemainingPct: 71, models: [] });
  assert.equal(freshness.fresh, false);
  assert.equal(freshness.status, 'stale_closed_loading');
});

test('smoke: traverses open ShadowRoot inside popover to detect top-right spinner', async () => {
  const guard = loadGuard();
  const shadowSpinner = makeEl({
    tagName: 'svg',
    rect: { top: 10, left: 280, width: 16, height: 16 },
    style: { animationName: 'spin', animationIterationCount: 'infinite' },
  });
  const shadowHost = makeEl({
    tagName: 'agy-spinner',
    rect: { top: 10, left: 280, width: 16, height: 16 },
    shadowRoot: { nodeType: 11, children: [shadowSpinner] },
  });
  const popover = makeEl({
    tagName: 'div',
    rect: { top: 0, left: 0, width: 320, height: 220 },
    children: [
      makeEl({ tagName: 'span', text: 'Usage', rect: { top: 10, left: 10, width: 50, height: 20 } }),
      shadowHost,
      makeEl({ tagName: 'div', text: 'Weekly limit\n71% left\n5h limit\n76% left', rect: { top: 50, left: 10, width: 260, height: 100 } }),
    ],
  });

  const { doc, win } = makeEnv([popover]);
  const hit = guard.detectLoadingInContainer(popover, win);
  assert.equal(hit?.desc, 'svg:css-infinite(spin)');
});

test('regression: ignores Antigravity chat messages mentioning Weekly limit / 5h limit / Loading and isolates quota to real overlay popover', () => {
  const guard = loadGuard();
  // Reproduce the exact chat transcript block that previously fooled findUsageContainer & detectLoadingInContainer
  const chatMessage = makeEl({
    tagName: 'div',
    rect: { top: 80, left: 260, width: 736, height: 260 },
    style: { position: 'static' },
    children: [
      makeEl({
        tagName: 'p',
        text: '打开瞬间 / 结束瞬间：锁定的容器里是不是 Weekly limit / 5h limit，以及 1440ms 前后数值有没有变化',
        rect: { top: 90, left: 260, width: 736, height: 23 },
      }),
      makeEl({
        tagName: 'strong',
        text: '「查看 Loading 冒烟诊断」→「复制冒烟诊断」',
        rect: { top: 120, left: 260, width: 280, height: 20 },
      }),
      makeEl({
        tagName: 'pre',
        text: 'Usage\nWeekly limit\n12% left\n5h limit\n5% left',
        rect: { top: 150, left: 260, width: 400, height: 100 },
      }),
    ],
  });

  const { doc, win } = makeEnv([chatMessage]);
  // 1. Before the real overlay popover opens, findUsageContainer MUST return null despite chat prose & code blocks
  assert.equal(guard.findUsageContainer(doc, win), null);
  // 2. And the bold Chinese sentence containing "Loading" MUST NOT trigger loading detection
  assert.equal(guard.detectLoadingInContainer(chatMessage, win), null);

  // 3. Even if no real popover opened (sawContainer=false), parseGooglePageSnapshot must NOT harvest chat numbers
  const noPanelParsed = parseGooglePageSnapshot({
    url: 'https://antigravity.google.com/remote/r/test',
    title: 'Antigravity',
    text: chatMessage.innerText,
    usageText: '',
    usageProbe: { sawContainer: false, containerText: '', sawLoading: false, loadingFinished: false },
  });
  assert.equal(noPanelParsed.codingQuota.remainingPct, null);
  assert.equal(noPanelParsed.codingQuota.weeklyRemainingPct, null);
  assert.equal(noPanelParsed.usageFreshness.fresh, false);
  assert.equal(noPanelParsed.usageFreshness.status, 'no_panel');

  // 4. Once the real fixed-position Usage popover opens, it is uniquely selected and parsed cleanly without chat leakage
  const realPopover = makeEl({
    tagName: 'div',
    rect: { top: 380, left: 200, width: 325, height: 230 },
    style: { position: 'fixed' },
    children: [
      makeEl({ tagName: 'span', text: 'Usage', rect: { top: 390, left: 212, width: 35, height: 16 } }),
      makeEl({
        tagName: 'div',
        text: 'Gemini Models\nWeekly limit\n68% left\nResets in 2d 12h\n5h limit\n65% left\nResets in 56m',
        rect: { top: 416, left: 212, width: 300, height: 160 },
      }),
    ],
  });
  const env2 = makeEnv([chatMessage, realPopover]);
  assert.equal(guard.findUsageContainer(env2.doc, env2.win), realPopover);

  const isolatedParsed = parseGooglePageSnapshot({
    url: 'https://antigravity.google.com/remote/r/test',
    title: 'Antigravity',
    text: `${chatMessage.innerText}\n${realPopover.innerText}`,
    usageText: realPopover.innerText,
    usageProbe: {
      sawContainer: true,
      containerText: realPopover.innerText,
      sawLoading: true,
      loadingFinished: true,
      loadingDurationMs: 1440,
      loadingSignature: 'svg:css-infinite(spin)',
    },
  });
  assert.equal(isolatedParsed.codingQuota.weeklyRemainingPct, 68);
  assert.equal(isolatedParsed.codingQuota.remainingPct, 65);
  assert.equal(isolatedParsed.usageFreshness.fresh, true);
});

test('regression: finds wide Settings -> Models modal with "Weekly Limit Remaining / Five Hour Limit Remaining" on non-/settings URL', async () => {
  const guard = loadGuard();
  const modelsPane = makeEl({
    tagName: 'div',
    rect: { top: 40, left: 260, width: 760, height: 680 },
    children: [
      makeEl({ tagName: 'div', text: 'Manage your model quota and credits.', rect: { top: 48, left: 280, width: 400, height: 22 } }),
      makeEl({
        tagName: 'div',
        text: [
          'Plan',
          'Your plan: Google AI Pro',
          'You can upgrade to a Google AI Ultra plan to receive higher rate limits.',
          'Upgrade to AI Ultra',
        ].join('\n'),
        rect: { top: 80, left: 280, width: 700, height: 80 },
      }),
      makeEl({
        tagName: 'div',
        text: [
          'Gemini Models',
          'Weekly Limit Remaining',
          'You have used some of your weekly limit, it will fully refresh in 2 days, 11 hours.',
          '65%',
          'Five Hour Limit Remaining',
          'You have used some of your 5-hour limit, it will fully refresh in 13 minutes.',
          '57%',
          'Claude and GPT models',
          'Weekly Limit Remaining',
          '100%',
          'Five Hour Limit Remaining',
          '100%',
        ].join('\n'),
        rect: { top: 380, left: 280, width: 700, height: 280 },
      }),
    ],
  });
  const settingsModal = makeEl({
    tagName: 'div',
    attrs: { role: 'dialog' },
    rect: { top: 20, left: 60, width: 980, height: 740 },
    style: { position: 'fixed' },
    children: [
      makeEl({ tagName: 'nav', text: 'Settings\nGeneral\nModels\nBrowser', rect: { top: 40, left: 70, width: 180, height: 680 } }),
      modelsPane,
    ],
  });

  const { doc, win } = makeEnv([settingsModal]);
  win.location = { href: 'https://antigravity.google.com/' };

  const found = guard.findUsageContainer(doc, win);
  assert.ok(found, 'expected Settings -> Models overlay container to be detected');

  const clock = makeFakeClock();
  const probe = await guard.waitForUsageSettled({
    doc,
    win,
    now: clock.now,
    sleep: clock.sleep,
    initialObserveMs: 300,
    loadingTimeoutMs: 3000,
    settleAfterDoneMs: 200,
    pollIntervalMs: 100,
  });

  const parsed = parseGooglePageSnapshot({
    url: 'https://antigravity.google.com/',
    title: 'Antigravity',
    text: settingsModal.innerText,
    usageText: probe.containerText,
    usageProbe: probe,
  });
  assert.equal(parsed.usageFreshness.fresh, true);
  assert.equal(parsed.tier, 'ai_pro');
  assert.equal(parsed.codingQuota.weeklyRemainingPct, 65);
  assert.equal(parsed.codingQuota.remainingPct, 57);
  assert.equal(parsed.weeklyCooldownMinutes, 2 * 1440 + 11 * 60);
  assert.equal(parsed.codingCooldownMinutes, 13);
});
