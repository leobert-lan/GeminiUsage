import test from 'node:test';
import assert from 'node:assert/strict';

import { parseGooglePageSnapshot } from '../src/pageParser.js';

test('parses English Google Flow / AI Pro page text accurately', () => {
  const now = new Date('2026-12-24T08:00:00.000Z');
  const res = parseGooglePageSnapshot(
    {
      url: 'https://labs.google/fx/tools/flow',
      title: 'Flow - Google Labs',
      accountHints: ['Google Account: Alice Dev (alice.dev@gmail.com)'],
      text: 'Google AI Pro\n840 / 1,000 AI credits remaining\nResets Jan 15, 2027',
    },
    now
  );

  assert.equal(res.email, 'alice.dev@gmail.com');
  assert.equal(res.tier, 'ai_pro');
  assert.equal(res.videoCredits.remaining, 840);
  assert.equal(res.videoCredits.monthlyTotal, 1000);
  assert.equal(res.resetDate, '2027-01-15');
});

test('parses Chinese Google One / Whisk page text and cooldown hints', () => {
  const now = new Date('2026-12-24T08:00:00.000Z');
  const res = parseGooglePageSnapshot(
    {
      url: 'https://labs.google/fx/tools/whisk',
      title: 'Google Whisk',
      accountHints: ['Google 账号：bob@gmail.com'],
      text: 'Google AI Ultra 会员\n剩余 23,500 AI 积分\n将于 1月5日 重置\n当前已达上限，1小时45分后恢复',
    },
    now
  );

  assert.equal(res.email, 'bob@gmail.com');
  assert.equal(res.tier, 'ai_ultra');
  assert.equal(res.videoCredits.remaining, 23500);
  assert.equal(res.resetDate, '2027-01-05');
  assert.equal(res.codingCooldownMinutes, 105);
});

test('parses Antigravity Web per-model quotas and weekly percentage', () => {
  const res = parseGooglePageSnapshot({
    url: 'https://antigravity.google.com/settings/usage',
    title: 'Antigravity',
    accountHints: ['Google Account: alice@gmail.com'],
    text: 'Google AI Pro\nGemini 4 Neon: 82%\nClaude Sonnet 4.5: 60%\nWeekly limit: 70%\nResets in 2h 15m',
  });

  assert.equal(res.pageKind, 'antigravity_web');
  assert.equal(res.email, 'alice@gmail.com');
  assert.equal(res.codingQuota.remainingPct, 82);
  assert.equal(res.codingQuota.weeklyRemainingPct, 70);
  assert.equal(res.codingQuota.models.length, 2);
  assert.equal(res.codingCooldownMinutes, 135);
});

test('ignores pricing-table marketing credits on one.google.com/plans', () => {
  const res = parseGooglePageSnapshot({
    url: 'https://one.google.com/plans',
    title: 'Google One Plans',
    text: 'Google AI Pro $19.99/mo 1,000 monthly AI credits\nGoogle AI Ultra 25,000 monthly AI credits',
  });

  assert.equal(res.videoCredits.remaining, null);
  assert.equal(res.tier, null);
});

test('parses English cooldown duration strings', () => {
  const res = parseGooglePageSnapshot({
    text: 'Usage limit reached. Your quota resets in 2h 30m.',
  });

  assert.equal(res.codingCooldownMinutes, 150);
});
