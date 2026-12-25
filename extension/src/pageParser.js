/**
 * Google AI Page Signal Parser (Antigravity Web + Google Flow / Whisk)
 *
 * 设计职责：
 * 1. 识别 `antigravity.google.com` 网页端的编程额度（短窗剩余 %、周池余量 %、分模型配额列表、冷却倒计时）。
 * 2. 识别 `flow.google` / `labs.google` 网页端的视频积分（AI Credits 剩余 / 月总额 / 清零日期）。
 * 3. 过滤套餐营销页（如 `one.google.com/plans`）的宣传数字，避免把广告文案误判为个人余额。
 * 4. 提取精简的诊断片段 `rawExcerpt`，方便页面改版后在总端界面直接查看原文并微调规则。
 */

const MONTH_MAP = {
  jan: 1, january: 1,
  feb: 2, february: 2,
  mar: 3, march: 3,
  apr: 4, april: 4,
  may: 5,
  jun: 6, june: 6,
  jul: 7, july: 7,
  aug: 8, august: 8,
  sep: 9, sept: 9, september: 9,
  oct: 10, october: 10,
  nov: 11, november: 11,
  dec: 12, december: 12,
};

function parseNumericToken(raw) {
  if (!raw) return null;
  const cleaned = String(raw).replace(/,/g, '').trim();
  const num = Number(cleaned);
  return Number.isFinite(num) ? num : null;
}

function isPricingMarketingPage(url) {
  return /one\.google\.com\/(plans|about|ai-plan)/i.test(String(url || ''));
}

function isAntigravityPage(url, title) {
  return /antigravity\.google/i.test(String(url || '')) || /antigravity/i.test(String(title || ''));
}

function extractDiagnosticExcerpt(text) {
  const lines = String(text || '')
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(Boolean);

  const signalRe = /(%|credit|quota|reset|limit|weekly|gemini|neon|carbon|claude|pro|ultra|积分|额度|重置|剩余|冷却)/i;
  const matched = [];
  let charCount = 0;
  for (const line of lines) {
    if (!signalRe.test(line)) continue;
    const clipped = line.slice(0, 140);
    if (charCount + clipped.length > 950) break;
    matched.push(clipped);
    charCount += clipped.length + 1;
  }
  return matched.join('\n');
}

function parseAntigravityQuotas(text, signals) {
  const models = [];
  const seenModels = new Set();

  // 匹配类似 "Gemini 4 Neon ... 82%" 或 "Gemini 3 Pro: 65%" 或 "Claude Sonnet 40%"
  const modelLineRe = /\b(Gemini[\w .-]{0,24}|Claude[\w .-]{0,24}|GPT[\w .-]{0,20})[^\n%]{0,36}?(\d{1,3})\s*%/gi;
  let m;
  while ((m = modelLineRe.exec(text)) !== null) {
    const name = m[1].replace(/[:：-]+$/, '').trim();
    const pct = Number(m[2]);
    if (pct >= 0 && pct <= 100 && name.length >= 4 && !seenModels.has(name.toLowerCase())) {
      seenModels.add(name.toLowerCase());
      models.push({ name, remainingPct: pct });
    }
  }

  let weeklyRemainingPct = null;
  const weekEn = text.match(/weekly[^\n%]{0,30}?(\d{1,3})\s*%/i)
    || text.match(/(\d{1,3})\s*%[^\n]{0,20}?weekly/i);
  const weekZh = text.match(/(?:每周|周额度|周上限)[^\n%]{0,20}?(\d{1,3})\s*%/);
  if (weekZh) {
    weeklyRemainingPct = Number(weekZh[1]);
    signals.push(`识别周额度余量：${weeklyRemainingPct}%`);
  } else if (weekEn) {
    weeklyRemainingPct = Number(weekEn[1]);
    signals.push(`识别 Weekly 余量：${weeklyRemainingPct}%`);
  }

  let remainingPct = null;
  const genericRem = text.match(/(\d{1,3})\s*%\s*(?:remaining|left|available)/i)
    || text.match(/(?:剩余|可用)(?:额度)?[^\n%]{0,12}?(\d{1,3})\s*%/);
  if (genericRem) {
    remainingPct = Number(genericRem[1]);
    signals.push(`识别编程剩余百分比：${remainingPct}%`);
  } else if (models.length > 0) {
    // 优先取 Gemini 模型的余量，否则取最高可用模型余量
    const geminiItem = models.find((item) => /gemini/i.test(item.name));
    remainingPct = geminiItem ? geminiItem.remainingPct : models[0].remainingPct;
    signals.push(`从模型列表提取编程余量：${(geminiItem || models[0]).name} (${remainingPct}%)`);
  }

  if (remainingPct === null && /individual quota reached|quota reached|usage limit reached|额度已用完|达到上限/i.test(text)) {
    remainingPct = 0;
    signals.push('检测到限额耗尽文案（余量 0%）');
  }

  return { remainingPct, weeklyRemainingPct, models };
}

function parseCooldownMinutes(text, signals) {
  // 支持 "resets in 3d 4h 20m" / "resets in 2h 30m" / "available in 45m"
  const enCooldown = text.match(
    /(?:resets?|available|refreshes?|try again)\s+in\s+(?:(\d+)\s*d(?:ays?)?\s*)?(?:(\d+)\s*h(?:ours?|rs?)?\s*)?(?:(\d+)\s*m(?:in(?:utes?)?)?)?/i
  );
  if (enCooldown && (enCooldown[1] || enCooldown[2] || enCooldown[3])) {
    const d = Number(enCooldown[1] || 0);
    const h = Number(enCooldown[2] || 0);
    const m = Number(enCooldown[3] || 0);
    const total = d * 1440 + h * 60 + m;
    if (total > 0) {
      signals.push(`识别冷却倒计时：${d ? `${d}天` : ''}${h}小时${m}分`);
      return total;
    }
  }

  const zhCooldown = text.match(/(?:(\d+)\s*天\s*)?(?:(\d+)\s*小时\s*)?(?:(\d+)\s*分钟?)后(?:重置|恢复|可用|刷新)/);
  if (zhCooldown && (zhCooldown[1] || zhCooldown[2] || zhCooldown[3])) {
    const d = Number(zhCooldown[1] || 0);
    const h = Number(zhCooldown[2] || 0);
    const m = Number(zhCooldown[3] || 0);
    const total = d * 1440 + h * 60 + m;
    if (total > 0) {
      signals.push(`识别中文冷却倒计时：${d ? `${d}天` : ''}${h}小时${m}分`);
      return total;
    }
  }

  return null;
}

/**
 * 从页面可见文本与辅助线索中提取结构化额度信息。
 */
export function parseGooglePageSnapshot({ url = '', title = '', text = '', accountHints = [] } = {}, now = new Date()) {
  const signals = [];
  const combinedHints = [...accountHints, title, text].join('\n');
  const pageKind = isAntigravityPage(url, title)
    ? 'antigravity_web'
    : /flow\.google|labs\.google/i.test(url)
      ? 'flow_web'
      : 'generic';

  // 1. 提取当前登录邮箱（优先来自 Google 头像 aria-label 的 accountHints）
  const emailRegex = /[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}/g;
  let email = null;
  for (const hint of accountHints) {
    const match = String(hint || '').match(emailRegex);
    if (match && match[0]) {
      email = match[0].toLowerCase();
      signals.push(`从账号入口识别邮箱：${email}`);
      break;
    }
  }
  if (!email) {
    const fallbackMatch = text.match(emailRegex);
    if (fallbackMatch && fallbackMatch[0]) {
      email = fallbackMatch[0].toLowerCase();
      signals.push(`从页面文本识别邮箱：${email}`);
    }
  }

  // 2. 提取套餐类型（非套餐宣传页才自动采信，避免 one.google.com/plans 同屏列出所有档位造成误判）
  let tier = null;
  if (!isPricingMarketingPage(url)) {
    if (/google\s+ai\s+ultra|\bai\s+ultra\b/i.test(combinedHints)) {
      tier = 'ai_ultra';
      signals.push('识别套餐：Google AI Ultra');
    } else if (/google\s+ai\s+pro|google\s+one\s+ai\s+premium|\bai\s+pro\b/i.test(combinedHints)) {
      tier = 'ai_pro';
      signals.push('识别套餐：Google AI Pro');
    }
  }

  // 3. 提取视频积分 (AI Credits) — 跳过营销价目表页
  let remaining = null;
  let monthlyTotal = null;

  if (!isPricingMarketingPage(url)) {
    const fractionMatch = text.match(/(\d[\d,]*)\s*\/\s*(\d[\d,]*)\s*(?:monthly\s+)?(?:ai\s+)?(?:credits?|积分)/i);
    if (fractionMatch) {
      remaining = parseNumericToken(fractionMatch[1]);
      monthlyTotal = parseNumericToken(fractionMatch[2]);
      signals.push(`识别积分分数：${remaining} / ${monthlyTotal}`);
    }

    if (remaining === null) {
      const enMatch = text.match(/(\d[\d,]*)\s*(?:ai\s+)?credits?(?:\s+(?:remaining|left|available))?/i);
      const zhMatch = text.match(/(?:剩余|可用|当前)\s*(\d[\d,]*)\s*(?:点|个)?\s*(?:AI\s*)?(?:视频)?积分/i)
        || text.match(/(?:AI\s*)?(?:视频)?积分[:：\s]*(\d[\d,]*)/i);

      if (zhMatch) {
        remaining = parseNumericToken(zhMatch[1]);
        signals.push(`识别中文积分文本：${remaining}`);
      } else if (enMatch) {
        remaining = parseNumericToken(enMatch[1]);
        signals.push(`识别英文积分文本：${remaining}`);
      }
    }
  } else {
    signals.push('跳过套餐价目宣传页积分数字，防止误采广告文案');
  }

  // 4. 提取清零/续订日期
  let resetDate = null;
  const zhDateMatch = text.match(/(?:(?:重置|清零|刷新|续订)[^\n]{0,12}?)?(?:(\d{4})\s*年\s*)?(\d{1,2})\s*月\s*(\d{1,2})\s*日/);
  if (zhDateMatch && /(重置|清零|刷新|续订|到期|reset|renew)/i.test(text)) {
    const y = zhDateMatch[1] ? Number(zhDateMatch[1]) : inferYear(Number(zhDateMatch[2]), Number(zhDateMatch[3]), now);
    resetDate = formatYMD(y, Number(zhDateMatch[2]), Number(zhDateMatch[3]));
    signals.push(`识别清零/续订日期：${resetDate}`);
  }

  if (!resetDate) {
    const enDateMatch = text.match(/(?:resets?|renews?|refreshes?)\s+(?:on\s+)?([A-Za-z]{3,9})\s+(\d{1,2})(?:,?\s*(\d{4}))?/i);
    if (enDateMatch) {
      const m = MONTH_MAP[enDateMatch[1].toLowerCase()];
      const d = Number(enDateMatch[2]);
      if (m && d >= 1 && d <= 31) {
        const y = enDateMatch[3] ? Number(enDateMatch[3]) : inferYear(m, d, now);
        resetDate = formatYMD(y, m, d);
        signals.push(`识别英文清零日期：${resetDate}`);
      }
    }
  }

  // 5. 提取 Antigravity 编程额度与冷却倒计时
  const codingQuota = parseAntigravityQuotas(text, signals);
  const codingCooldownMinutes = parseCooldownMinutes(text, signals);

  return {
    url,
    title,
    pageKind,
    email,
    tier,
    videoCredits: {
      remaining,
      monthlyTotal,
    },
    codingQuota: {
      remainingPct: codingQuota.remainingPct,
      weeklyRemainingPct: codingQuota.weeklyRemainingPct,
      models: codingQuota.models,
    },
    resetDate,
    codingCooldownMinutes,
    rawExcerpt: extractDiagnosticExcerpt(text),
    signals,
  };
}

function inferYear(month, day, now) {
  const candidate = new Date(now.getFullYear(), month - 1, day);
  const today = new Date(now.getFullYear(), now.getMonth(), now.getDate());
  return candidate >= today ? now.getFullYear() : now.getFullYear() + 1;
}

function formatYMD(year, month, day) {
  return `${year}-${String(month).padStart(2, '0')}-${String(day).padStart(2, '0')}`;
}
