// Package flowcdp manages transient, per-account isolated headless Chrome instances over
// native Chrome DevTools Protocol (CDP) to collect Google Flow video credits without
// requiring browser extensions or persistent multi-profile Chrome windows.
//
// 核心机制：
//   - 每个账号独占一个隔离目录（默认 `<dataDir>/flow-profiles/<id>`），与日常 Chrome 完全隔离。
//   - 首次登录由用户通过 `flow-browser.ps1 login <id>` 弹出正规 Chrome 窗口人工登录一次。
//   - 日常采集由 Go 总端按需或低频定时（默认每 6 小时）瞬时拉起 `--headless=new` 进程约 4~8 秒，
//     经 loopback CDP WebSocket 读取 `labs.google/fx/tools/flow` 页面可见文本与积分面板，
//     解析出视频积分与清零日期后立即关闭浏览器进程，平时零常驻内存。
//   - 严格遵守边界：若重定向至登录或人机验证页，立即退出并标记待人工重登，绝不尝试绕过任何验证。
package flowcdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gemini-usage-hub/internal/model"
)

const (
	CollectorTypeFlow = "flow_cdp"
	SourceFlowCDP     = "flow_cdp"
	NodeIDPrefix      = "flow_"
	DefaultFlowURL    = "https://labs.google/fx/tools/flow"
)

// PageSnapshot is the raw observation returned by the headless browser fetcher.
type PageSnapshot struct {
	URL          string   `json:"url"`
	Text         string   `json:"text"`
	AccountHints []string `json:"accountHints"`
}

// Fetcher abstracts headless CDP page capture for deterministic unit testing.
type Fetcher interface {
	Fetch(ctx context.Context, chromePath, profileDir, targetURL string) (PageSnapshot, error)
}

// ProfileStatus summarizes local login readiness of one isolated Flow Chrome directory.
type ProfileStatus struct {
	ID         string `json:"id"`
	Email      string `json:"email"`
	Label      string `json:"label"`
	ProfileDir string `json:"profileDir"`
	HasProfile bool   `json:"hasProfile"`
}

// RuntimeStatus summarizes local Chrome binary and per-account Flow profile readiness.
type RuntimeStatus struct {
	Enabled     bool            `json:"enabled"`
	ChromePath  string          `json:"chromePath"`
	ChromeReady bool            `json:"chromeReady"`
	ProfilesDir string          `json:"profilesDir"`
	Error       string          `json:"error,omitempty"`
	CheckedAt   string          `json:"checkedAt"`
	Profiles    []ProfileStatus `json:"profiles"`
}

// ProfileRefreshResult holds the converted Video-only ReportRequest and diagnostics.
type ProfileRefreshResult struct {
	Profile    model.WSLProfile
	Report     model.ReportRequest
	OK         bool
	NeedsLogin bool
	DurationMs int64
	Message    string
}

type inflightCall struct {
	done chan struct{}
	res  ProfileRefreshResult
}

// Runner coordinates transient headless Chrome CDP captures with singleflight coalescing.
type Runner struct {
	Fetcher        Fetcher
	DefaultDataDir string // Base data dir used when FlowSettings.ProfilesDir is empty
	Now            func() time.Time

	mu       sync.Mutex
	inFlight map[string]*inflightCall
}

func NewRunner(defaultDataDir string, fetcher Fetcher) *Runner {
	if fetcher == nil {
		fetcher = ChromeCDPFetcher{}
	}
	return &Runner{
		Fetcher:        fetcher,
		DefaultDataDir: defaultDataDir,
		Now:            time.Now,
		inFlight:       make(map[string]*inflightCall),
	}
}

func (r *Runner) ResolveChromePath(cfg model.FlowSettings) string {
	if p := strings.TrimSpace(cfg.ChromePath); p != "" {
		return p
	}
	return detectDefaultChromePath()
}

func (r *Runner) ResolveProfilesDir(cfg model.FlowSettings) string {
	if d := strings.TrimSpace(cfg.ProfilesDir); d != "" {
		return d
	}
	base := strings.TrimSpace(r.DefaultDataDir)
	if base == "" {
		base = "data"
	}
	return filepath.Join(base, "flow-profiles")
}

func (r *Runner) ProfileDir(cfg model.FlowSettings, profileID string) string {
	return filepath.Join(r.ResolveProfilesDir(cfg), strings.ToLower(strings.TrimSpace(profileID)))
}

func profileDisplayLabel(p model.WSLProfile) string {
	if strings.TrimSpace(p.Label) != "" {
		return strings.TrimSpace(p.Label)
	}
	if at := strings.IndexByte(p.Email, '@'); at > 0 {
		return p.Email[:at]
	}
	return p.ID
}

// Diagnose inspects local Chrome availability and whether each profile directory has been initialized.
func (r *Runner) Diagnose(cfg model.FlowSettings, profiles []model.WSLProfile) RuntimeStatus {
	chromePath := r.ResolveChromePath(cfg)
	profilesDir := r.ResolveProfilesDir(cfg)
	st := RuntimeStatus{
		Enabled:     cfg.Enabled,
		ChromePath:  chromePath,
		ProfilesDir: profilesDir,
		CheckedAt:   r.Now().UTC().Format(time.RFC3339),
		Profiles:    make([]ProfileStatus, 0, len(profiles)),
	}
	if chromePath == "" {
		st.Error = "未在本机检测到 Chrome / Edge 可执行文件，请在设置中指定 Chrome 路径"
	} else if info, err := os.Stat(chromePath); err != nil || info.IsDir() {
		st.Error = fmt.Sprintf("指定的浏览器路径无效：%s", chromePath)
	} else {
		st.ChromeReady = true
	}

	for _, p := range profiles {
		if !p.Enabled || strings.TrimSpace(p.ID) == "" {
			continue
		}
		dir := r.ProfileDir(cfg, p.ID)
		// Chrome creates Default/Preferences + Network/Cookies once a user has opened/signed in to a profile.
		_, errPref := os.Stat(filepath.Join(dir, "Default", "Preferences"))
		_, errCookies := os.Stat(filepath.Join(dir, "Default", "Network", "Cookies"))
		_, errCookiesOld := os.Stat(filepath.Join(dir, "Default", "Cookies"))
		hasProf := errPref == nil && (errCookies == nil || errCookiesOld == nil)
		st.Profiles = append(st.Profiles, ProfileStatus{
			ID:         p.ID,
			Email:      p.Email,
			Label:      profileDisplayLabel(p),
			ProfileDir: dir,
			HasProfile: hasProf,
		})
	}
	return st
}

// RefreshProfile runs one transient headless Chrome CDP capture for a profile (with singleflight).
func (r *Runner) RefreshProfile(ctx context.Context, cfg model.FlowSettings, p model.WSLProfile) ProfileRefreshResult {
	r.mu.Lock()
	if existing, ok := r.inFlight[p.ID]; ok {
		r.mu.Unlock()
		select {
		case <-existing.done:
			return existing.res
		case <-ctx.Done():
			return ProfileRefreshResult{Profile: p, OK: false, Message: "等待并发 Flow 采集超时"}
		}
	}
	call := &inflightCall{done: make(chan struct{})}
	r.inFlight[p.ID] = call
	r.mu.Unlock()

	res := r.executeRefreshProfile(ctx, cfg, p)
	call.res = res

	r.mu.Lock()
	delete(r.inFlight, p.ID)
	r.mu.Unlock()
	close(call.done)
	return res
}

func (r *Runner) executeRefreshProfile(ctx context.Context, cfg model.FlowSettings, p model.WSLProfile) ProfileRefreshResult {
	start := r.Now()
	chromePath := r.ResolveChromePath(cfg)
	if chromePath == "" {
		return ProfileRefreshResult{Profile: p, OK: false, Message: "未找到本机 Chrome 可执行文件"}
	}
	profDir := r.ProfileDir(cfg, p.ID)
	if _, err := os.Stat(filepath.Join(profDir, "Default", "Preferences")); err != nil {
		return ProfileRefreshResult{
			Profile:    p,
			OK:         false,
			NeedsLogin: true,
			DurationMs: r.Now().Sub(start).Milliseconds(),
			Message:    fmt.Sprintf("Flow 浏览器目录尚未初始化，请运行 flow-browser.ps1 login %s", p.ID),
		}
	}

	timeoutSec := cfg.TimeoutSeconds
	if timeoutSec < 10 {
		timeoutSec = 30
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	targetURL := strings.TrimSpace(cfg.TargetURL)
	if targetURL == "" {
		targetURL = DefaultFlowURL
	}

	snap, err := r.Fetcher.Fetch(runCtx, chromePath, profDir, targetURL)
	durMs := r.Now().Sub(start).Milliseconds()
	if err != nil {
		return ProfileRefreshResult{
			Profile:    p,
			OK:         false,
			DurationMs: durMs,
			Message:    fmt.Sprintf("Flow CDP 采集异常：%v", err),
		}
	}

	parsed := ParseFlowPage(snap.URL, snap.Text, snap.AccountHints, r.Now())
	if !parsed.OK {
		msg := parsed.Reason
		if parsed.NeedsLogin {
			msg = fmt.Sprintf("Flow 网页未登录，请运行 flow-browser.ps1 login %s", p.ID)
		}
		return ProfileRefreshResult{
			Profile:    p,
			OK:         false,
			NeedsLogin: parsed.NeedsLogin,
			DurationMs: durMs,
			Message:    msg,
		}
	}

	email := strings.TrimSpace(strings.ToLower(p.Email))
	if email == "" && parsed.Email != "" {
		email = parsed.Email
	}
	// Note: NodeID reuses `wsl_<id>` so Flow updates merge cleanly onto the same account without creating extra browser nodes.
	report := model.ReportRequest{
		NodeID:        "wsl_" + p.ID,
		NodeLabel:     "WSL · " + profileDisplayLabel(p),
		CollectorType: "wsl_agy",
		Account: model.ReportAccountInput{
			Email:           email,
			Label:           profileDisplayLabel(p),
			Tier:            p.Tier,
			BillingResetDay: p.BillingResetDay,
		},
		Video: &model.ReportVideoInput{
			Remaining:    parsed.Remaining,
			MonthlyTotal: parsed.MonthlyTotal,
			ResetDate:    parsed.ResetDate,
			Source:       SourceFlowCDP,
		},
	}

	remText := "未知"
	if parsed.Remaining != nil {
		remText = fmt.Sprintf("%d", *parsed.Remaining)
	}
	return ProfileRefreshResult{
		Profile:    p,
		Report:     report,
		OK:         true,
		DurationMs: durMs,
		Message:    fmt.Sprintf("Flow 同步成功：%s 点 (%dms)", remText, durMs),
	}
}

// RefreshProfiles refreshes enabled profiles with bounded concurrency (max 2 Chrome instances simultaneously).
func (r *Runner) RefreshProfiles(ctx context.Context, cfg model.FlowSettings, profiles []model.WSLProfile, targetID string) []ProfileRefreshResult {
	if !cfg.Enabled {
		return nil
	}
	target := strings.TrimSpace(strings.ToLower(targetID))
	matched := make([]model.WSLProfile, 0, len(profiles))
	for _, p := range profiles {
		if !p.Enabled || strings.TrimSpace(p.ID) == "" {
			continue
		}
		if target == "" || target == "all" || target == strings.ToLower(p.ID) || target == "wsl_"+strings.ToLower(p.ID) {
			matched = append(matched, p)
		}
	}
	if len(matched) == 0 {
		return nil
	}

	results := make([]ProfileRefreshResult, len(matched))
	sem := make(chan struct{}, 2)
	var wg sync.WaitGroup
	for i, prof := range matched {
		wg.Add(1)
		go func(idx int, p model.WSLProfile) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = r.RefreshProfile(ctx, cfg, p)
		}(i, prof)
	}
	wg.Wait()
	return results
}

// ChromeCDPFetcher launches a transient `--headless=new` Chrome process bound to an isolated
// `--user-data-dir`, reads Flow credits via native CDP WebSocket, and closes Chrome cleanly.
type ChromeCDPFetcher struct{}

func (ChromeCDPFetcher) Fetch(ctx context.Context, chromePath, profileDir, targetURL string) (PageSnapshot, error) {
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		return PageSnapshot{}, err
	}
	portFile := filepath.Join(profileDir, "DevToolsActivePort")
	_ = os.Remove(portFile)

	cmd := exec.CommandContext(
		ctx,
		chromePath,
		"--headless=new",
		"--user-data-dir="+profileDir,
		"--remote-debugging-port=0",
		"--remote-debugging-address=127.0.0.1",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-gpu",
		"--disable-background-networking",
		"--window-size=1280,900",
		targetURL,
	)
	configureHiddenProcess(cmd)

	if err := cmd.Start(); err != nil {
		return PageSnapshot{}, fmt.Errorf("start chrome: %w", err)
	}

	exitedCh := make(chan error, 1)
	go func() { exitedCh <- cmd.Wait() }()

	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-exitedCh:
		case <-time.After(2 * time.Second):
		}
	}()

	// 1. Wait for DevToolsActivePort file written by Chrome once loopback CDP listener is ready.
	port, err := waitDevToolsPort(ctx, portFile, exitedCh)
	if err != nil {
		return PageSnapshot{}, err
	}

	// 2. Discover the page target's WebSocket debugger URL.
	wsURL, err := waitPageWSURL(ctx, port)
	if err != nil {
		return PageSnapshot{}, err
	}

	ws, err := dialLocalWS(ctx, wsURL)
	if err != nil {
		return PageSnapshot{}, err
	}
	defer ws.Close()

	// 3. Poll visible DOM & shadow DOM text until Flow credits appear or login redirect is detected.
	var lastSnap PageSnapshot
	clickedProfile := false
	pollStart := time.Now()
	msgID := 1

	for {
		if ctx.Err() != nil {
			break
		}
		snap, evalErr := cdpEvalSnapshot(ctx, ws, &msgID)
		if evalErr == nil {
			lastSnap = snap
			if IsLoginOrChallengeURL(snap.URL) {
				break
			}
			parsed := ParseFlowPage(snap.URL, snap.Text, snap.AccountHints, time.Now())
			if parsed.OK && parsed.Remaining != nil {
				break
			}
			// After 3.5s of SPA hydration, click the profile/credits button once if Flow credits sit inside the avatar menu.
			if !clickedProfile && time.Since(pollStart) >= 3500*time.Millisecond {
				clickedProfile = true
				_ = cdpClickProfileMenu(ctx, ws, &msgID)
			}
		}

		if time.Since(pollStart) >= 16*time.Second {
			break
		}
		select {
		case <-ctx.Done():
			return lastSnap, nil
		case <-time.After(600 * time.Millisecond):
		}
	}

	// Best-effort graceful browser close before defer kill
	_ = cdpSendNoWait(ctx, ws, &msgID, "Browser.close", nil)
	return lastSnap, nil
}

func waitDevToolsPort(ctx context.Context, portFile string, exitedCh <-chan error) (string, error) {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case err := <-exitedCh:
			return "", fmt.Errorf("chrome 提前退出（可能该目录正被登录窗口占用）: %v", err)
		default:
		}
		if raw, err := os.ReadFile(portFile); err == nil {
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if len(lines) > 0 && strings.TrimSpace(lines[0]) != "" {
				return strings.TrimSpace(lines[0]), nil
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return "", errors.New("等待 Chrome DevToolsActivePort 超时")
}

func waitPageWSURL(ctx context.Context, port string) (string, error) {
	client := &http.Client{Timeout: 3 * time.Second}
	listURL := "http://127.0.0.1:" + port + "/json/list"
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
		resp, err := client.Do(req)
		if err == nil {
			var targets []struct {
				Type                 string `json:"type"`
				URL                  string `json:"url"`
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&targets)
			_ = resp.Body.Close()
			for _, t := range targets {
				if t.Type == "page" && strings.HasPrefix(t.WebSocketDebuggerURL, "ws://") {
					return t.WebSocketDebuggerURL, nil
				}
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return "", errors.New("未在 CDP 目标列表中找到 page 会话")
}

func cdpSendNoWait(ctx context.Context, ws *cdpWS, msgID *int, method string, params map[string]any) error {
	id := *msgID
	*msgID++
	req := map[string]any{"id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	b, _ := json.Marshal(req)
	return ws.WriteText(ctx, b)
}

func cdpCall(ctx context.Context, ws *cdpWS, msgID *int, method string, params map[string]any) (json.RawMessage, error) {
	id := *msgID
	*msgID++
	req := map[string]any{"id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	b, _ := json.Marshal(req)
	if err := ws.WriteText(ctx, b); err != nil {
		return nil, err
	}

	readDeadline := time.Now().Add(8 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(readDeadline) {
		readDeadline = dl
	}
	rctx, cancel := context.WithDeadline(ctx, readDeadline)
	defer cancel()

	for {
		msg, err := ws.ReadText(rctx)
		if err != nil {
			return nil, err
		}
		var env struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(msg, &env); err != nil || env.ID != id {
			continue // skip async CDP events
		}
		if env.Error != nil {
			return nil, errors.New(env.Error.Message)
		}
		return env.Result, nil
	}
}

const jsCollectFlowSnapshot = `(() => {
  const chunks = [];
  const seen = new Set();
  const bodyText = (document.body && document.body.innerText) ? document.body.innerText : '';
  if (bodyText) { chunks.push(bodyText); seen.add(bodyText.trim()); }
  const hints = [];
  const hintSeen = new Set();
  const stack = document.body ? [document.body] : [];
  let visited = 0;
  while (stack.length > 0 && visited < 12000) {
    const el = stack.pop();
    if (!el) continue;
    visited++;
    if (el.nodeType === 1 && el.getAttribute) {
      const al = (el.getAttribute('aria-label') || el.getAttribute('title') || el.getAttribute('alt') || '').trim();
      if (al && (al.includes('@') || /Google Account|Google 账|Google 帐/i.test(al)) && !hintSeen.has(al)) {
        hintSeen.add(al);
        hints.push(al);
      }
    }
    if (el.shadowRoot) {
      const sr = (el.shadowRoot.textContent || '').replace(/[ \t]+/g, ' ').trim();
      if (sr && !seen.has(sr) && !bodyText.includes(sr.slice(0, 60))) {
        seen.add(sr);
        chunks.push(sr);
      }
      stack.push(el.shadowRoot);
    }
    const ch = el.children;
    if (ch) {
      for (let i = ch.length - 1; i >= 0; i--) stack.push(ch[i]);
    }
  }
  return JSON.stringify({
    url: window.location.href || '',
    text: chunks.join('\n').slice(0, 40000),
    accountHints: hints.slice(0, 12)
  });
})()`

const jsClickFlowProfile = `(() => {
  const re = /(?:google\s+account|profile|credits?|积分|点数|账号|帐号)/i;
  const stack = document.body ? [document.body] : [];
  let visited = 0;
  let best = null;
  while (stack.length > 0 && visited < 10000) {
    const el = stack.pop();
    if (!el) continue;
    visited++;
    if (el.nodeType === 1) {
      const tag = el.tagName.toLowerCase();
      const role = (el.getAttribute('role') || '').toLowerCase();
      if (tag === 'button' || tag === 'a' || role === 'button' || el.hasAttribute('aria-haspopup')) {
        const label = (el.innerText || el.getAttribute('aria-label') || el.getAttribute('title') || '').replace(/\s+/g, ' ').trim();
        if (label && label.length <= 80 && re.test(label)) {
          const r = el.getBoundingClientRect();
          if (r.width > 1 && r.height > 1) {
            best = el;
            break;
          }
        }
      }
    }
    if (el.shadowRoot) stack.push(el.shadowRoot);
    if (el.children) {
      for (let i = el.children.length - 1; i >= 0; i--) stack.push(el.children[i]);
    }
  }
  if (best) { best.click(); return true; }
  return false;
})()`

func cdpEvalSnapshot(ctx context.Context, ws *cdpWS, msgID *int) (PageSnapshot, error) {
	raw, err := cdpCall(ctx, ws, msgID, "Runtime.evaluate", map[string]any{
		"expression":    jsCollectFlowSnapshot,
		"returnByValue": true,
	})
	if err != nil {
		return PageSnapshot{}, err
	}
	var resp struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Result.Value == "" {
		return PageSnapshot{}, errors.New("empty evaluate result")
	}
	var snap PageSnapshot
	if err := json.Unmarshal([]byte(resp.Result.Value), &snap); err != nil {
		return PageSnapshot{}, err
	}
	return snap, nil
}

func cdpClickProfileMenu(ctx context.Context, ws *cdpWS, msgID *int) error {
	_, err := cdpCall(ctx, ws, msgID, "Runtime.evaluate", map[string]any{
		"expression":    jsClickFlowProfile,
		"returnByValue": true,
	})
	return err
}
