import test from 'node:test';
import assert from 'node:assert/strict';

import {
  computeNextScheduledRun,
  isWithinActiveWindow,
  normalizeHubConfig,
  resolveSweepUrls,
} from '../src/hubClient.js';

test('default config uses Flow-only sweep and filters legacy antigravity URLs unless opted in', () => {
  const def = normalizeHubConfig({});
  assert.equal(def.captureAntigravityWeb, false);
  assert.deepEqual(resolveSweepUrls(def), [
    'https://labs.google/fx/tools/flow',
    'https://one.google.com/ai/activity',
  ]);

  const legacy = normalizeHubConfig({
    targetUrls: [
      'https://antigravity.google.com',
      'https://one.google.com/ai/activity',
      'https://labs.google/fx/tools/flow',
    ],
  });
  assert.deepEqual(resolveSweepUrls(legacy), [
    'https://one.google.com/ai/activity',
    'https://labs.google/fx/tools/flow',
  ]);

  const optedIn = normalizeHubConfig({
    captureAntigravityWeb: true,
    targetUrls: ['https://antigravity.google.com', 'https://labs.google/fx/tools/flow'],
  });
  assert.deepEqual(resolveSweepUrls(optedIn), [
    'https://antigravity.google.com',
    'https://labs.google/fx/tools/flow',
  ]);
});

test('default active window is 08:00 to 22:00', () => {
  const cfg = normalizeHubConfig({});
  assert.equal(cfg.activeStartHour, 8);
  assert.equal(cfg.activeEndHour, 22);

  assert.equal(isWithinActiveWindow(cfg, new Date(2026, 11, 25, 7, 59)), false);
  assert.equal(isWithinActiveWindow(cfg, new Date(2026, 11, 25, 8, 0)), true);
  assert.equal(isWithinActiveWindow(cfg, new Date(2026, 11, 25, 21, 59)), true);
  assert.equal(isWithinActiveWindow(cfg, new Date(2026, 11, 25, 22, 0)), false);
  assert.equal(isWithinActiveWindow(cfg, new Date(2026, 11, 25, 2, 30)), false);
});

test('computeNextScheduledRun stays inside 08:00-22:00 and jumps overnight to next 08:00', () => {
  const cfg = { intervalHours: 6, activeStartHour: 8, activeEndHour: 22 };

  // 08:00 -> 14:00 (same day)
  const n1 = computeNextScheduledRun(cfg, new Date(2026, 11, 25, 8, 0));
  assert.equal(n1.getDate(), 25);
  assert.equal(n1.getHours(), 14);

  // 14:00 -> 20:00 (same day)
  const n2 = computeNextScheduledRun(cfg, new Date(2026, 11, 25, 14, 0));
  assert.equal(n2.getDate(), 25);
  assert.equal(n2.getHours(), 20);

  // 20:00 + 6h = 02:00 (outside window) -> clamped to next day 08:00
  const n3 = computeNextScheduledRun(cfg, new Date(2026, 11, 25, 20, 0));
  assert.equal(n3.getDate(), 26);
  assert.equal(n3.getHours(), 8);
  assert.equal(n3.getMinutes(), 0);

  // Startup at 23:15 -> next day 08:00
  const n4 = computeNextScheduledRun(cfg, new Date(2026, 11, 25, 23, 15));
  assert.equal(n4.getDate(), 26);
  assert.equal(n4.getHours(), 8);

  // Startup at 03:30 -> same day 08:00
  const n5 = computeNextScheduledRun(cfg, new Date(2026, 11, 25, 3, 30));
  assert.equal(n5.getDate(), 25);
  assert.equal(n5.getHours(), 8);
});
