/**
 * On-Demand Active Tab Signal Collector
 *
 * 仅在用户主动点击扩展内“采集当前页”按钮时，通过 `chrome.scripting.executeScript`
 * 注入到当前激活标签页执行一次，读取可见文本与 Google 账号入口 aria-label。
 * 不读取 Cookie/Token，不驻留后台监听。
 */

(() => {
  const accountHints = [];
  const selectors = [
    'a[aria-label*="@"]',
    'button[aria-label*="@"]',
    'img[alt*="@"]',
    '[title*="@"]',
    'a[aria-label*="Google Account"]',
    'a[aria-label*="Google 账号"]',
    'a[aria-label*="Google 帐号"]',
  ];

  const seen = new Set();
  for (const sel of selectors) {
    document.querySelectorAll(sel).forEach((el) => {
      const candidate =
        el.getAttribute('aria-label') ||
        el.getAttribute('title') ||
        el.getAttribute('alt') ||
        '';
      const trimmed = candidate.trim();
      if (trimmed && !seen.has(trimmed)) {
        seen.add(trimmed);
        accountHints.push(trimmed);
      }
    });
  }

  const rawText = (document.body?.innerText || '').slice(0, 40000);

  return {
    url: window.location.href,
    title: document.title || '',
    text: rawText,
    accountHints,
  };
})();
