/**
 * Google AI Page Signal Parser (Antigravity Web + Google One AI Credits + Google Flow / Labs)
 *
 * 设计职责：
 * 1. 分组识别 Antigravity 网页端（Model -> View Usage 弹窗 / Settings -> Usage）的多模型组双限额：
 *    - 每组（如 Gemini Models、Claude and GPT models）同时提取 5h limit 与 Weekly limit 及各自重置倒计时。
 *    - 自动识别 "X% used" / "已使用 X%" 并反算为剩余百分比 (100 - X)。
 *    - 过滤 "Upgrade to AI Ultra" / "Higher limits on AI Ultra" 促销文案，避免将 Pro 账号误判为 Ultra。
 * 2. 识别 Google One AI Credits（one.google.com/ai/activity）与 Flow / Labs 视频积分，
 *    过滤套餐营销页与历史明细中的单笔扣费行（如 "-10 credits"）。
 * 3. 提取精准的诊断片段 rawExcerpt（不再把 "Projects" 误当 "Pro"），便于页面改版后排障。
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
  if (raw === null || raw === undefined || raw === '') return null;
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

function isStorageLine(line) {
  return /(?:storage|google\s+drive|gmail|photos|\b\d+(?:\.\d+)?\s*(?:gb|tb|mb)\b|存储空间|云端硬盘)/i.test(line);
}

function isWeeklyAnchor(line) {
  return /(?:weekly\s*(?:limit|quota|cap|pool)?|\b7[-\s]?days?\b|\b7d\b|total\s*(?:quota|limit)|overall\s*(?:quota|limit)|每周|周额度|周上限|周配额|周限额|周池|总额度|总配额|总上限|7天)/i.test(line);
}

function isFiveHourAnchor(line) {
  return /(?:\b5h\b|5[-\s]?hours?|five[-\s]?hours?|short\s*window|rolling\s*window|session\s*(?:limit|quota)|5小时|5h\s*额度|短窗|当前时段)/i.test(line);
}

function isGroupHeader(line) {
  const s = line.trim();
  if (!s || s.length > 48) return false;
  if (/%/.test(s) || isWeeklyAnchor(s) || isFiveHourAnchor(s) || /^resets?\b/i.test(s)) return false;
  return (
    /^gemini\s+models?$/i.test(s) ||
    /^claude\s+(?:and|&|\/)\s+gpt\s+models?$/i.test(s) ||
    /^(?:third[-\s]?party|partner)\s+models?$/i.test(s) ||
    /^(?:gemini|claude|gpt|openai)\b[\w .()\/&-]{1,30}\bmodels?$/i.test(s) ||
    /^(?:gemini|claude|gpt)\s*\([^)]{1,18}\)$/i.test(s)
  );
}

/**
 * 从单行或短文本片段中解析剩余百分比，自动处理 "X% used" / "已用 X%" 反算。
 * 注意：严格要求 "used" 与百分比相邻构成用量表达，避免 Settings -> Models 的解释句
 * "You have used some of your weekly limit, ... 65%" 把剩余 65% 误反算为 35%。
 */
function extractRemainingPctFromSnippet(snippet) {
  if (!snippet || isStorageLine(snippet)) return null;
  const match = snippet.match(/(\d{1,3})\s*%/);
  if (!match) return null;
  const rawPct = Number(match[1]);
  if (!Number.isFinite(rawPct) || rawPct < 0 || rawPct > 100) return null;

  const isRemaining = /(?:remaining|left|available|剩余|可用|余量)/i.test(snippet);
  const isUsedPct =
    /\d{1,3}\s*%\s*(?:used|consumed|spent|utilized)\b/i.test(snippet) ||
    /\b(?:used|consumed|spent|utilized)\s*[:：]?\s*\d{1,3}\s*%/i.test(snippet) ||
    /(?:已用|已使用|已消耗|占用)[^\n%]{0,8}\d{1,3}\s*%|\d{1,3}\s*%\s*(?:已用|已使用|已消耗)/.test(snippet);
  if (isUsedPct && !isRemaining) {
    return Math.max(0, Math.min(100, 100 - rawPct));
  }
  return rawPct;
}

/**
 * 解析相对或绝对重置时间，返回 { minutes, text } 或 null。
 */
function parseResetInfo(snippet, now = new Date()) {
  if (!snippet) return null;

  // 1. English relative:
  //    "Resets in 2d", "Resets in 3h 37m", "Resets in 4 days 18 hours",
  //    "it will fully refresh in 2 days, 11 hours.", "refresh in 13 minutes."
  const enRel = snippet.match(
    /(?:resets?|available|refresh(?:es)?|try again)\s+in\s+(?:(\d+)\s*d(?:ays?)?(?:\s*,\s*|\s+and\s+|\s*))?(?:(\d+)\s*h(?:ours?|rs?)?(?:\s*,\s*|\s+and\s+|\s*))?(?:(\d+)\s*m(?:in(?:utes?)?)?)?/i
  );
  if (enRel && (enRel[1] || enRel[2] || enRel[3])) {
    const d = Number(enRel[1] || 0);
    const h = Number(enRel[2] || 0);
    const m = Number(enRel[3] || 0);
    const total = d * 1440 + h * 60 + m;
    if (total > 0) {
      const parts = [];
      if (d) parts.push(`${d}d`);
      if (h) parts.push(`${h}h`);
      if (m) parts.push(`${m}m`);
      return { minutes: total, text: parts.join(' ') };
    }
  }

  // 2. Chinese relative: "2天4小时后重置", "1小时45分后恢复", "45分钟后可用"
  const zhRel = snippet.match(
    /(?:(\d+)\s*天\s*)?(?:(\d+)\s*小时\s*)?(?:(\d+)\s*分钟?)后(?:重置|恢复|可用|刷新)/
  );
  if (zhRel && (zhRel[1] || zhRel[2] || zhRel[3])) {
    const d = Number(zhRel[1] || 0);
    const h = Number(zhRel[2] || 0);
    const m = Number(zhRel[3] || 0);
    const total = d * 1440 + h * 60 + m;
    if (total > 0) {
      const parts = [];
      if (d) parts.push(`${d}天`);
      if (h) parts.push(`${h}小时`);
      if (m) parts.push(`${m}分`);
      return { minutes: total, text: parts.join('') };
    }
  }

  // 3. Absolute clock time: "Resets at 3:45 PM", "Resets at 15:45", "今日 15:45 重置"
  const enAbs = snippet.match(/(?:resets?|refresh(?:es)?|available)\s+(?:at\s+)?(\d{1,2}):(\d{2})\s*(am|pm)?/i);
  const zhAbs = snippet.match(/(?:今日|今天|明日|明天)?\s*(\d{1,2}):(\d{2})\s*(?:重置|恢复|刷新)/);
  const absMatch = enAbs || zhAbs;
  if (absMatch) {
    let hour = Number(absMatch[1]);
    const min = Number(absMatch[2]);
    const meridiem = (absMatch[3] || '').toLowerCase();
    if (meridiem === 'pm' && hour < 12) hour += 12;
    if (meridiem === 'am' && hour === 12) hour = 0;
    if (hour >= 0 && hour <= 23 && min >= 0 && min <= 59) {
      const target = new Date(now.getTime());
      target.setHours(hour, min, 0, 0);
      if (/明日|明天/.test(snippet) || target <= now) {
        target.setDate(target.getDate() + 1);
      }
      const diffMin = Math.max(1, Math.round((target.getTime() - now.getTime()) / 60000));
      return {
        minutes: diffMin,
        text: `${String(hour).padStart(2, '0')}:${String(min).padStart(2, '0')}`,
      };
    }
  }

  return null;
}

function extractDiagnosticExcerpt(text) {
  const lines = String(text || '')
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(Boolean);

  // Word-boundary \bpro\b / \bultra\b avoids false matches on "Projects" / "No Project".
  const signalRe =
    /(%|credit|quota|reset|limit|weekly|usage|\b5h\b|5-hour|five hour|gemini|claude|\bgpt\b|\bpro\b|\bultra\b|积分|点数|额度|用量|重置|剩余|冷却|每周|周上限)/i;
  const matched = [];
  let charCount = 0;
  for (const line of lines) {
    if (!signalRe.test(line)) continue;
    const clipped = line.slice(0, 140);
    if (charCount + clipped.length > 950) break;
    matched.push(clipped);
    charCount += clipped.length + 1;
  }

  if (matched.length > 0) return matched.join('\n');
  // Fallback to leading visible lines so failed captures still expose what page was rendered.
  return lines.slice(0, 12).map((l) => l.slice(0, 120)).join('\n').slice(0, 450);
}

/**
 * 去除套餐升级推销文案后再判断当前账号所属套餐，避免 "Upgrade to AI Ultra" 或
 * "You can upgrade to a Google AI Ultra plan to receive higher rate limits." 将 Pro 账号误判为 Ultra。
 */
function stripUpsellPhrases(text) {
  return String(text || '')
    .replace(/upgrade\s+to\s+(?:(?:a|an|the)\s+)?(?:google\s+)?ai\s+(?:pro|ultra)(?:\s+plan)?/gi, '')
    .replace(/higher\s+limits\s+on\s+(?:(?:a|an|the)\s+)?(?:google\s+)?ai\s+(?:pro|ultra)(?:\s+plan)?/gi, '')
    .replace(/(?:get|try|switch\s+to|unlock)\s+(?:(?:a|an|the)\s+)?(?:google\s+)?ai\s+(?:pro|ultra)(?:\s+plan)?/gi, '')
    .replace(/(?:升级(?:至|到|为)?|开通|订阅)\s*(?:google\s+)?ai\s+(?:pro|ultra)/gi, '');
}

function isQuotaDescriptionLine(line) {
  return /^you\s+have\s+used\b/i.test(line) || /\bwill\s+fully\s+refresh\s+in\b/i.test(line);
}

function parseAntigravityQuotas(text, widgets, signals, now) {
  const lines = String(text || '')
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(Boolean);

  const groups = [];
  let currentGroup = null;
  let topFiveHourPct = null;
  let topFiveHourReset = null;
  let topWeeklyPct = null;
  let topWeeklyReset = null;

  const ensureGroup = (name) => {
    const existing = groups.find((g) => g.name.toLowerCase() === name.toLowerCase());
    if (existing) return existing;
    const g = {
      name,
      remainingPct: null,
      weeklyRemainingPct: null,
      cooldownMinutes: null,
      resetText: '',
      weeklyCooldownMinutes: null,
      weeklyResetText: '',
    };
    groups.push(g);
    return g;
  };

  const hasAnyFiveHourAnchor = lines.some((l) => isFiveHourAnchor(l));

  // Pass 1: Section-aware scanner (handles Antigravity Web "Usage" nested popover & Settings -> Models)
  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i];
    if (isStorageLine(line)) continue;

    if (isGroupHeader(line)) {
      currentGroup = ensureGroup(line);
      continue;
    }

    if (isQuotaDescriptionLine(line)) continue;

    const weekly = isWeeklyAnchor(line);
    const fiveH = isFiveHourAnchor(line);
    if (weekly || fiveH) {
      // Collect current line plus up to 2 trailing lines belonging to this metric block.
      // 说明句（如 "You have used some of your weekly limit, it will fully refresh in 2 days, 11 hours."）
      // 属于当前指标块的附属描述与重置倒计时，不得视为下一个新指标锚点而提前截断。
      const windowLines = [line];
      for (let j = i + 1; j < Math.min(lines.length, i + 3); j += 1) {
        const next = lines[j];
        if (!isQuotaDescriptionLine(next) && (isGroupHeader(next) || isWeeklyAnchor(next) || isFiveHourAnchor(next))) break;
        windowLines.push(next);
      }

      const sameLinePct = extractRemainingPctFromSnippet(line);
      const sameLineReset = parseResetInfo(line, now);
      let pct = sameLinePct;
      let reset = sameLineReset;
      let resetFromTrailingLine = false;
      for (let k = 1; k < windowLines.length; k += 1) {
        const wl = windowLines[k];
        if (pct === null) pct = extractRemainingPctFromSnippet(wl);
        if (reset === null) {
          const parsedReset = parseResetInfo(wl, now);
          if (parsedReset) {
            reset = parsedReset;
            resetFromTrailingLine = true;
          }
        }
      }

      if (weekly) {
        // Guard: on compact single-line pages ("Weekly limit: 70%\nResets in 2h 15m") without a 5h anchor,
        // a trailing short countdown (<= 6h) refers to the short rolling window rather than the weekly cap.
        const treatTrailingResetAsShortWindow =
          reset &&
          resetFromTrailingLine &&
          sameLinePct !== null &&
          !hasAnyFiveHourAnchor &&
          reset.minutes <= 6 * 60;

        if (currentGroup) {
          if (pct !== null && currentGroup.weeklyRemainingPct === null) currentGroup.weeklyRemainingPct = pct;
          if (reset && !treatTrailingResetAsShortWindow && currentGroup.weeklyCooldownMinutes === null) {
            currentGroup.weeklyCooldownMinutes = reset.minutes;
            currentGroup.weeklyResetText = reset.text;
          }
        } else {
          if (pct !== null && topWeeklyPct === null) topWeeklyPct = pct;
          if (reset && !treatTrailingResetAsShortWindow && topWeeklyReset === null) topWeeklyReset = reset;
        }
        if (treatTrailingResetAsShortWindow && topFiveHourReset === null) {
          topFiveHourReset = reset;
        }
      } else if (fiveH) {
        if (currentGroup) {
          if (pct !== null && currentGroup.remainingPct === null) currentGroup.remainingPct = pct;
          if (reset && currentGroup.cooldownMinutes === null) {
            currentGroup.cooldownMinutes = reset.minutes;
            currentGroup.resetText = reset.text;
          }
        } else {
          if (pct !== null && topFiveHourPct === null) topFiveHourPct = pct;
          if (reset && topFiveHourReset === null) topFiveHourReset = reset;
        }
      }
    }
  }

  // Filter out group headers that had no quota numbers (e.g. menu headings)
  const validGroups = groups.filter((g) => g.remainingPct !== null || g.weeklyRemainingPct !== null);

  // Pass 2: Fallback single-line model quota regex ("Gemini 4 Neon: 82%", "Claude Sonnet 4.5: 60%")
  if (validGroups.length === 0) {
    const seenModels = new Set();
    const modelLineRe = /\b(Gemini[\w .-]{0,24}|Claude[\w .-]{0,24}|GPT[\w .-]{0,20})[^\n%]{0,36}?(\d{1,3})\s*%/gi;
    let m;
    while ((m = modelLineRe.exec(text)) !== null) {
      const fullLine = m[0];
      if (isStorageLine(fullLine) || isWeeklyAnchor(fullLine)) continue;
      const name = m[1].replace(/[:：-]+$/, '').trim();
      const pct = extractRemainingPctFromSnippet(fullLine);
      if (pct !== null && name.length >= 4 && !seenModels.has(name.toLowerCase())) {
        seenModels.add(name.toLowerCase());
        validGroups.push({
          name,
          remainingPct: pct,
          weeklyRemainingPct: null,
          cooldownMinutes: null,
          resetText: '',
          weeklyCooldownMinutes: null,
          weeklyResetText: '',
        });
      }
    }
  }

  // Pass 3: Fallback progressbar widget inspection (aria-valuenow / role="progressbar")
  if (validGroups.length === 0 && Array.isArray(widgets)) {
    for (const w of widgets) {
      if (w?.pct === null || w?.pct === undefined || !Number.isFinite(w.pct)) continue;
      const ctx = `${w.ariaLabel || ''} ${w.context || ''}`;
      if (isStorageLine(ctx)) continue;
      const pct = /(?:used|已用)/i.test(ctx) && !/(?:remaining|left|剩余)/i.test(ctx) ? 100 - w.pct : w.pct;
      if (isWeeklyAnchor(ctx) && topWeeklyPct === null) {
        topWeeklyPct = pct;
      } else if (isFiveHourAnchor(ctx) && topFiveHourPct === null) {
        topFiveHourPct = pct;
      }
    }
  }

  // Choose primary coding quota summary: prefer Gemini group, else first valid group, else top-level
  const primaryGroup =
    validGroups.find((g) => /gemini/i.test(g.name)) ||
    validGroups[0] ||
    null;

  let remainingPct = primaryGroup?.remainingPct ?? topFiveHourPct;
  let weeklyRemainingPct = primaryGroup?.weeklyRemainingPct ?? topWeeklyPct;
  let cooldownMinutes = primaryGroup?.cooldownMinutes ?? topFiveHourReset?.minutes ?? null;
  let weeklyCooldownMinutes = primaryGroup?.weeklyCooldownMinutes ?? topWeeklyReset?.minutes ?? null;

  // Generic remaining fallback ONLY when neither 5h anchor nor group matched, and skip weekly/storage lines
  if (remainingPct === null) {
    for (const line of lines) {
      if (isStorageLine(line) || isWeeklyAnchor(line)) continue;
      if (/(\d{1,3})\s*%\s*(?:remaining|left|available)/i.test(line) || /(?:剩余|可用)(?:额度)?[^\n%]{0,12}?(\d{1,3})\s*%/.test(line)) {
        const pct = extractRemainingPctFromSnippet(line);
        if (pct !== null) {
          remainingPct = pct;
          signals.push(`识别 5H 余量：${remainingPct}%`);
          break;
        }
      }
    }
  }

  // Generic standalone reset fallback when no structured timer was bound
  if (cooldownMinutes === null && weeklyCooldownMinutes === null) {
    for (const line of lines) {
      const info = parseResetInfo(line, now);
      if (!info) continue;
      if (isWeeklyAnchor(line) || info.minutes >= 24 * 60) {
        weeklyCooldownMinutes = info.minutes;
        signals.push(`识别周重置倒计时：${info.text}`);
      } else {
        cooldownMinutes = info.minutes;
        signals.push(`识别冷却倒计时：${info.text}`);
      }
      break;
    }
  }

  if (remainingPct === null && /individual quota reached|quota reached|usage limit reached|额度已用完|达到上限/i.test(text)) {
    remainingPct = 0;
    signals.push('检测到限额耗尽文案（5H 余量 0%）');
  }

  if (remainingPct !== null) signals.push(`5H 额度：${remainingPct}%`);
  if (weeklyRemainingPct !== null) signals.push(`周总额度：${weeklyRemainingPct}%`);
  if (primaryGroup?.resetText) signals.push(`5H 重置：${primaryGroup.resetText}`);
  if (primaryGroup?.weeklyResetText) signals.push(`周重置：${primaryGroup.weeklyResetText}`);

  const models = validGroups.map((g) => {
    const item = {
      name: g.name,
      remainingPct: g.remainingPct ?? -1,
    };
    if (g.weeklyRemainingPct !== null) item.weeklyRemainingPct = g.weeklyRemainingPct;
    if (g.resetText) item.resetText = g.resetText;
    if (g.weeklyResetText) item.weeklyResetText = g.weeklyResetText;
    return item;
  });

  return {
    remainingPct,
    weeklyRemainingPct,
    cooldownMinutes,
    weeklyCooldownMinutes,
    models,
  };
}

function parseVideoCredits(text, url, signals) {
  let remaining = null;
  let monthlyTotal = null;

  if (isPricingMarketingPage(url)) {
    signals.push('跳过套餐价目宣传页积分数字，防止误采广告文案');
    return { remaining, monthlyTotal };
  }

  // Filter out signed transaction ledger rows like "-10 credits" / "+1,000 credits"
  const lines = String(text || '')
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter((l) => l && !/^[+-]\s*\d[\d,]*(?:\s*(?:ai\s+)?credits?)?$/i.test(l));
  const cleanText = lines.join('\n');

  const fractionMatch = cleanText.match(
    /(?<![+-])(\d[\d,]*)\s*\/\s*(\d[\d,]*)\s*(?:monthly\s+)?(?:ai\s+)?(?:credits?|积分|点数)/i
  );
  if (fractionMatch) {
    remaining = parseNumericToken(fractionMatch[1]);
    monthlyTotal = parseNumericToken(fractionMatch[2]);
    signals.push(`AI 积分：${remaining} / ${monthlyTotal}`);
    return { remaining, monthlyTotal };
  }

  // Multiline label-first balance card (e.g. "Your remaining Google Flow and AI credits\n840" or "剩余 AI 点数\n1,000")
  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i];
    if (/(?:remaining|available|current|balance)[^\n]{0,36}(?:ai\s+)?credits?|(?:剩余|可用|当前)[^\n]{0,16}(?:AI\s*)?(?:视频)?(?:积分|点数)|(?:AI\s*)?(?:视频)?(?:积分|点数)(?:余额|剩余)?$/i.test(line)) {
      const sameLine = line.match(/(?<![+-])(\d[\d,]*)/);
      if (sameLine) {
        remaining = parseNumericToken(sameLine[1]);
        signals.push(`AI 积分：${remaining}`);
        return { remaining, monthlyTotal };
      }
      if (i + 1 < lines.length) {
        const nextFrac = lines[i + 1].match(/^(\d[\d,]*)\s*\/\s*(\d[\d,]*)$/);
        if (nextFrac) {
          remaining = parseNumericToken(nextFrac[1]);
          monthlyTotal = parseNumericToken(nextFrac[2]);
          signals.push(`AI 积分：${remaining} / ${monthlyTotal}`);
          return { remaining, monthlyTotal };
        }
        const nextNum = lines[i + 1].match(/^(\d[\d,]*)(?:\s*(?:ai\s+)?credits?|积分|点数)?$/i);
        if (nextNum) {
          remaining = parseNumericToken(nextNum[1]);
          signals.push(`AI 积分：${remaining}`);
          return { remaining, monthlyTotal };
        }
      }
    }
  }

  const zhMatch =
    cleanText.match(/(?:剩余|可用|当前)\s*(\d[\d,]*)\s*(?:点|个)?\s*(?:AI\s*)?(?:视频)?(?:积分|点数)/i) ||
    cleanText.match(/(?:AI\s*)?(?:视频)?(?:积分|点数)[:：\s]+(\d[\d,]*)/i) ||
    cleanText.match(/(?<![+-])(\d[\d,]*)\s*(?:点)?\s*AI\s*(?:积分|点数)/i);
  if (zhMatch) {
    remaining = parseNumericToken(zhMatch[1]);
    signals.push(`AI 积分：${remaining}`);
    return { remaining, monthlyTotal };
  }

  // Avoid matching "-10 credits" inside activity rows by requiring non-negative prefix
  const enMatch = cleanText.match(/(?:^|[\s:(])(\d[\d,]*)\s*(?:ai\s+)?credits?(?:\s+(?:remaining|left|available))?/im);
  if (enMatch) {
    remaining = parseNumericToken(enMatch[1]);
    signals.push(`AI 积分：${remaining}`);
  }

  return { remaining, monthlyTotal };
}

/**
 * 过滤掉心跳与埋点日志请求，归类在 View Usage 采集窗口内观测到的业务网络请求。
 */
export function classifyUsageNetworkEvents(events) {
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
 * 综合 DOM loading 探针与网络观测结果，判定本次 Antigravity 额度采集是否确认新鲜。
 */
export function evaluateUsageFreshness(probe, codingQuota) {
  if (!probe) return null;
  const hasParsedQuota = Boolean(
    codingQuota &&
      (codingQuota.remainingPct !== null ||
        codingQuota.weeklyRemainingPct !== null ||
        (Array.isArray(codingQuota.models) && codingQuota.models.length > 0))
  );

  if (!probe.sawContainer && !hasParsedQuota) {
    return {
      status: 'no_panel',
      fresh: false,
      reason: '未找到 Antigravity 额度面板',
    };
  }
  if (probe.timedOutLoading) {
    return {
      status: 'stale_loading_timeout',
      fresh: false,
      reason: `额度面板 loading 超过 ${(probe.loadingDurationMs / 1000).toFixed(1)}s 未结束，当前页面仅为旧缓存`,
    };
  }
  if (probe.closedWhileLoading) {
    return {
      status: 'stale_closed_loading',
      fresh: false,
      reason: '额度面板在 loading 未结束前关闭，无法确认最新数据',
    };
  }
  if (probe.errorHint) {
    return {
      status: 'stale_error_ui',
      fresh: false,
      reason: `额度面板提示异常（${probe.errorHint}），当前可能为旧缓存`,
    };
  }

  const net = probe.network || classifyUsageNetworkEvents(probe.networkEvents);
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
  if (probe.sawLoading && probe.loadingFinished) {
    return {
      status: 'fresh',
      fresh: true,
      reason: `已确认 loading 结束（${probe.loadingDurationMs}ms，命中 ${probe.loadingSignature || 'spinner'}）`,
    };
  }
  return {
    status: 'fresh_no_spinner',
    fresh: true,
    reason: `面板已稳定（观察 ${probe.totalWaitMs || 0}ms 内未检测到 loading 圆圈）`,
  };
}

/**
 * 从页面可见文本、控件快照与辅助线索中提取结构化额度信息。
 */
export function parseGooglePageSnapshot(
  {
    url = '',
    title = '',
    text = '',
    usageText = '',
    accountHints = [],
    widgets = [],
    captureSteps = [],
    usageProbe = null,
    networkEvents = null,
    perfNetworkEvents = null,
  } = {},
  now = new Date()
) {
  const signals = [];
  const pageKind = isAntigravityPage(url, title)
    ? 'antigravity_web'
    : /one\.google\.com/i.test(url)
      ? 'google_one'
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
      signals.push(`账号：${email}`);
      break;
    }
  }
  if (!email) {
    const fallbackMatch = text.match(emailRegex);
    if (fallbackMatch && fallbackMatch[0]) {
      email = fallbackMatch[0].toLowerCase();
      signals.push(`账号：${email}`);
    }
  }

  // 2. 提取套餐类型（先过滤 "Upgrade to AI Ultra" 等促销文案，再匹配真实套餐）
  let tier = null;
  if (!isPricingMarketingPage(url)) {
    const tierSource = stripUpsellPhrases([...accountHints, title, text].join('\n'));
    if (/google\s+ai\s+ultra|\bai\s+ultra\b/i.test(tierSource)) {
      tier = 'ai_ultra';
      signals.push('套餐：AI Ultra');
    } else if (/google\s+ai\s+pro|google\s+one\s+ai\s+premium|\bai\s+pro\b/i.test(tierSource)) {
      tier = 'ai_pro';
      signals.push('套餐：AI Pro');
    }
  }

  // 3. 提取视频 / AI 积分
  const videoCredits = parseVideoCredits(text, url, signals);

  // 4. 提取清零/续订日期
  let resetDate = null;
  const zhDateMatch = text.match(/(?:(?:重置|清零|刷新|续订)[^\n]{0,12}?)?(?:(\d{4})\s*年\s*)?(\d{1,2})\s*月\s*(\d{1,2})\s*日/);
  if (zhDateMatch && /(重置|清零|刷新|续订|到期|reset|renew|refresh)/i.test(text)) {
    const y = zhDateMatch[1] ? Number(zhDateMatch[1]) : inferYear(Number(zhDateMatch[2]), Number(zhDateMatch[3]), now);
    resetDate = formatYMD(y, Number(zhDateMatch[2]), Number(zhDateMatch[3]));
    signals.push(`积分清零：${resetDate}`);
  }

  if (!resetDate) {
    const enDateMatch = text.match(
      /(?:next\s+refresh\s+date[:\s]*|(?:resets?|renews?|refreshes?)\s+(?:on\s+)?)([A-Za-z]{3,9})\s+(\d{1,2})(?:,?\s*(\d{4}))?/i
    );
    if (enDateMatch) {
      const m = MONTH_MAP[enDateMatch[1].toLowerCase()];
      const d = Number(enDateMatch[2]);
      if (m && d >= 1 && d <= 31) {
        const y = enDateMatch[3] ? Number(enDateMatch[3]) : inferYear(m, d, now);
        resetDate = formatYMD(y, m, d);
        signals.push(`积分清零：${resetDate}`);
      }
    }
  }

  // 5. 提取 Antigravity 编程双额度（5H + 周池 + 分模型组 + 双重置倒计时）
  // 隔离不变量：当运行在带 usageProbe 的 Antigravity 页面时，额度解析仅信任真正定位到的浮层弹窗文本，
  // 绝不回退扫描整页聊天记录，防止对话正文里提及的额度数字污染真实结果。
  const isolatedUsageText = String(usageText || usageProbe?.containerText || '').trim();
  const enforceIsolation =
    pageKind === 'antigravity_web' &&
    Boolean(usageProbe) &&
    (!usageProbe.sawContainer ||
      Boolean(isolatedUsageText) ||
      Object.prototype.hasOwnProperty.call(usageProbe, 'containerText'));
  const quotaSourceText = enforceIsolation ? isolatedUsageText : text;
  const codingQuota = enforceIsolation && !isolatedUsageText
    ? { remainingPct: null, weeklyRemainingPct: null, cooldownMinutes: null, weeklyCooldownMinutes: null, models: [] }
    : parseAntigravityQuotas(quotaSourceText, enforceIsolation ? [] : widgets, signals, now);

  // 6. 合并 Antigravity 弹窗 loading 探针与网络观测结果，得出新鲜度结论
  let enrichedProbe = null;
  let usageFreshness = null;
  if (usageProbe && typeof usageProbe === 'object') {
    const mergedNetEvents = Array.isArray(networkEvents) && networkEvents.length > 0
      ? networkEvents
      : Array.isArray(perfNetworkEvents)
        ? perfNetworkEvents
        : Array.isArray(usageProbe.networkEvents)
          ? usageProbe.networkEvents
          : [];
    const netSummary = classifyUsageNetworkEvents(mergedNetEvents);
    enrichedProbe = {
      ...usageProbe,
      networkSource: Array.isArray(networkEvents) && networkEvents.length > 0 ? 'main_hook' : 'perf_resource',
      networkEvents: mergedNetEvents.slice(-20),
      network: netSummary,
    };
    usageFreshness = evaluateUsageFreshness(enrichedProbe, codingQuota);
  }

  return {
    url,
    title,
    pageKind,
    email,
    tier,
    videoCredits,
    codingQuota: {
      remainingPct: codingQuota.remainingPct,
      weeklyRemainingPct: codingQuota.weeklyRemainingPct,
      models: codingQuota.models,
    },
    resetDate,
    codingCooldownMinutes: codingQuota.cooldownMinutes,
    weeklyCooldownMinutes: codingQuota.weeklyCooldownMinutes,
    captureSteps: Array.isArray(captureSteps) ? captureSteps : [],
    usageProbe: enrichedProbe,
    usageFreshness,
    rawExcerpt: extractDiagnosticExcerpt(isolatedUsageText || text),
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
