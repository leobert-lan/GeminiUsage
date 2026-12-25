import test from 'node:test';
import assert from 'node:assert/strict';

import { parseGooglePageSnapshot } from '../src/pageParser.js';

test('parses exact Antigravity Web nested Usage popover (Gemini + Claude/GPT dual limits + Pro upsell guard)', () => {
  const res = parseGooglePageSnapshot({
    url: 'https://antigravity.google.com',
    title: 'Antigravity',
    accountHints: ['Google Account: Alice (alice@gmail.com)'],
    text: [
      'Model',
      'Gemini Neon High New',
      'Gemini Carbon Medium',
      'Gemini Helium Medium New',
      'Gemini Hydrogen Medium',
      'Orchestrator Gemini Neon High New',
      'Claude Opus 5.5 Medium',
      'Claude Sonnet 5.5 Medium',
      'View Usage',
      'Google AI Pro',
      'Higher limits on AI Ultra',
      'Upgrade to AI Ultra',
      'Usage',
      'Gemini Models',
      'Weekly limit',
      '96% left',
      'Resets in 2d',
      '5h limit',
      '86% left',
      'Resets in 3h 37m',
      'Claude and GPT models',
      'Weekly limit',
      '100% left',
      '5h limit',
      '100% left',
    ].join('\n'),
  });

  assert.equal(res.pageKind, 'antigravity_web');
  assert.equal(res.email, 'alice@gmail.com');
  // Must NOT be fooled by "Upgrade to AI Ultra" / "Higher limits on AI Ultra"
  assert.equal(res.tier, 'ai_pro');
  assert.equal(res.codingQuota.remainingPct, 86);
  assert.equal(res.codingQuota.weeklyRemainingPct, 96);
  assert.equal(res.codingCooldownMinutes, 3 * 60 + 37);
  assert.equal(res.weeklyCooldownMinutes, 2 * 1440);
  assert.equal(res.codingQuota.models.length, 2);
  assert.deepEqual(res.codingQuota.models[0], {
    name: 'Gemini Models',
    remainingPct: 86,
    weeklyRemainingPct: 96,
    resetText: '3h 37m',
    weeklyResetText: '2d',
  });
  assert.deepEqual(res.codingQuota.models[1], {
    name: 'Claude and GPT models',
    remainingPct: 100,
    weeklyRemainingPct: 100,
  });
});

test('inverts "used" percentages into remaining percentages accurately', () => {
  const res = parseGooglePageSnapshot({
    url: 'https://antigravity.google.com/settings/usage',
    title: 'Antigravity',
    text: [
      'Gemini Models',
      '5-hour limit',
      '25% used',
      'Resets in 1h 20m',
      'Weekly limit',
      '70% used',
      'Resets in 4 days 12 hours',
    ].join('\n'),
  });

  assert.equal(res.codingQuota.remainingPct, 75);
  assert.equal(res.codingQuota.weeklyRemainingPct, 30);
  assert.equal(res.codingCooldownMinutes, 80);
  assert.equal(res.weeklyCooldownMinutes, 4 * 1440 + 12 * 60);
});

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

test('parses Google One AI credits activity without picking up storage % or negative deltas', () => {
  const now = new Date('2026-12-24T08:00:00.000Z');
  const res = parseGooglePageSnapshot(
    {
      url: 'https://one.google.com/ai/activity',
      title: 'Google One AI Credits',
      accountHints: ['Google Account: carol@gmail.com'],
      text: [
        'Google AI Pro',
        'Storage 45% of 2 TB used',
        'Your remaining Google Flow and AI credits',
        '720',
        'Next refresh date: Jan 10, 2027',
        'Recent activity',
        'Dec 24 · Veo video · -10 credits',
        '-10 credits',
      ].join('\n'),
    },
    now
  );

  assert.equal(res.pageKind, 'google_one');
  assert.equal(res.email, 'carol@gmail.com');
  assert.equal(res.codingQuota.remainingPct, null);
  assert.equal(res.videoCredits.remaining, 720);
  assert.equal(res.resetDate, '2027-01-10');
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

test('parses legacy single-line Antigravity Web per-model quotas and weekly percentage', () => {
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

test('does not misread Antigravity landing page Projects / Gemini Neon High as quota', () => {
  const res = parseGooglePageSnapshot({
    url: 'https://antigravity.google.com',
    title: 'Antigravity',
    text: 'Projects\nNo Project\nGeminiUsage\nGemini Neon High',
  });

  assert.equal(res.codingQuota.remainingPct, null);
  assert.equal(res.codingQuota.weeklyRemainingPct, null);
  assert.equal(res.codingQuota.models.length, 0);
  assert.equal(res.tier, null);
});

test('parses English cooldown duration strings', () => {
  const res = parseGooglePageSnapshot({
    text: 'Usage limit reached. Your quota resets in 2h 30m.',
  });

  assert.equal(res.codingQuota.remainingPct, 0);
  assert.equal(res.codingCooldownMinutes, 150);
});

test('parses Simplified Chinese Google One AI 点数 without false-matching description text', () => {
  const now = new Date('2026-12-25T05:00:00.000Z');
  const descOnly = parseGooglePageSnapshot(
    {
      url: 'https://one.google.com/ai/activity',
      text: 'AI 点数可让您在达到方案用量限额时继续使用 AI 模型和功能。\n升级方案可获享更高的用量限额',
    },
    now
  );
  assert.equal(descOnly.videoCredits.remaining, null);

  const withBal = parseGooglePageSnapshot(
    {
      url: 'https://one.google.com/ai/activity',
      accountHints: ['Google 账号：alice@gmail.com'],
      text: '剩余 AI 点数\n860 / 1,000\n重置时间：1月9日22:17',
    },
    now
  );
  assert.equal(withBal.email, 'alice@gmail.com');
  assert.equal(withBal.videoCredits.remaining, 860);
  assert.equal(withBal.videoCredits.monthlyTotal, 1000);
  assert.equal(withBal.resetDate, '2027-01-09');
});

test('parses Antigravity Settings -> Models panel with "Weekly/Five Hour Limit Remaining", comma timers, and "upgrade to a Google AI Ultra plan" upsell guard', () => {
  const res = parseGooglePageSnapshot({
    url: 'https://antigravity.google.com',
    title: 'Antigravity',
    accountHints: ['evan.lan0222@gmail.com'],
    text: [
      'Manage your model quota and credits.',
      'Plan',
      'Your plan: Google AI Pro',
      'You can upgrade to a Google AI Ultra plan to receive higher rate limits.',
      'Upgrade to AI Ultra',
      'Model Credits',
      'Enable AI credit overages',
      'Orchestrator Settings',
      'Orchestrator Model',
      'Gemini Neon High',
      'Executor Model',
      'Gemini Helium High',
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
  });

  assert.equal(res.pageKind, 'antigravity_web');
  assert.equal(res.email, 'evan.lan0222@gmail.com');
  // Must NOT be fooled by "You can upgrade to a Google AI Ultra plan"
  assert.equal(res.tier, 'ai_pro');
  // Must NOT invert 65% / 57% due to descriptive sentence "You have used some of your ..."
  assert.equal(res.codingQuota.weeklyRemainingPct, 65);
  assert.equal(res.codingQuota.remainingPct, 57);
  assert.equal(res.weeklyCooldownMinutes, 2 * 1440 + 11 * 60);
  assert.equal(res.codingCooldownMinutes, 13);
  assert.equal(res.codingQuota.models.length, 2);
  assert.deepEqual(res.codingQuota.models[0], {
    name: 'Gemini Models',
    remainingPct: 57,
    weeklyRemainingPct: 65,
    resetText: '13m',
    weeklyResetText: '2d 11h',
  });
  assert.deepEqual(res.codingQuota.models[1], {
    name: 'Claude and GPT models',
    remainingPct: 100,
    weeklyRemainingPct: 100,
  });
});
