// Package wslagy drives isolated official Antigravity CLI (`agy`) instances inside a local
// headless WSL2 Linux distribution to fetch deterministic per-account model quotas.
//
// 核心隔离机制：
//   - 无头 Debian WSL2 发行版（systemd=false，无桌面钥匙串服务）中，官方 agy CLI 自动将
//     OAuth 凭证落盘到各自 `$HOME/.gemini/` 目录，从而在不触碰宿主 Windows Credential Manager、
//     不调用未公开私有接口的前提下，实现多账号并发隔离采集。
//   - 每次调用直接传递参数数组给 `wsl.exe -d <distro> -- env HOME=... XDG_*=... <agy> usage --json`，
//     不经任何 shell 拼接，并显式隐藏 Windows 控制台窗口。
//   - 每个账号产出标准 `model.ReportRequest`（`CollectorType: "wsl_agy"`，`Coding.Source: "agy_cli"`，
//     `Video: nil`），与 Chrome 扩展采集的 Flow 视频积分按 Email 正交合并，互不覆盖。
package wslagy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"strings"
	"sync"
	"time"

	"gemini-usage-hub/internal/model"
)

const (
	CollectorTypeWSL = "wsl_agy"
	SourceAgyCLI     = "agy_cli"
	NodeIDPrefix     = "wsl_"
)

// ExecResult captures the outcome of a single WSL command execution.
type ExecResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
	Err      error
}

// Executor abstracts `wsl.exe` invocation so collector logic is unit-testable without live WSL.
type Executor interface {
	Run(ctx context.Context, distro string, args ...string) ExecResult
}

// WSLExecutor invokes Windows `wsl.exe -d <distro> -- <args...>`.
type WSLExecutor struct {
	WSLBinary string // defaults to "wsl.exe"
}

func (e WSLExecutor) Run(ctx context.Context, distro string, args ...string) ExecResult {
	bin := strings.TrimSpace(e.WSLBinary)
	if bin == "" {
		bin = "wsl.exe"
	}
	fullArgs := make([]string, 0, len(args)+3)
	fullArgs = append(fullArgs, "-d", distro, "--")
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, bin, fullArgs...)
	configureHiddenProcess(cmd)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return ExecResult{
		Stdout:   strings.TrimSpace(stdout.String()),
		Stderr:   strings.TrimSpace(stderr.String()),
		ExitCode: exitCode,
		Err:      err,
	}
}

// ProfileStatus summarizes local health and authentication readiness of one WSL profile.
type ProfileStatus struct {
	ID            string `json:"id"`
	NodeID        string `json:"nodeId"`
	Email         string `json:"email"`
	Label         string `json:"label"`
	Tier          string `json:"tier"`
	Enabled       bool   `json:"enabled"`
	HomeDir       string `json:"homeDir"`
	Authenticated bool   `json:"authenticated"`
}

// RuntimeStatus summarizes the WSL distro, agy binary version, and per-profile readiness.
type RuntimeStatus struct {
	Enabled      bool            `json:"enabled"`
	Distro       string          `json:"distro"`
	BinaryPath   string          `json:"binaryPath"`
	ProfilesRoot string          `json:"profilesRoot"`
	DistroReady  bool            `json:"distroReady"`
	BinaryReady  bool            `json:"binaryReady"`
	AgyVersion   string          `json:"agyVersion,omitempty"`
	Error        string          `json:"error,omitempty"`
	CheckedAt    string          `json:"checkedAt"`
	Profiles     []ProfileStatus `json:"profiles"`
}

// ProfileRefreshResult holds the converted ReportRequest plus execution diagnostics for one profile.
type ProfileRefreshResult struct {
	Profile    model.WSLProfile
	NodeID     string
	Report     model.ReportRequest
	Fresh      bool
	NeedsLogin bool
	DurationMs int64
	Message    string
}

type inflightCall struct {
	done chan struct{}
	res  ProfileRefreshResult
}

// Runner coordinates concurrent, singleflight-coalesced `agy usage --json` executions inside WSL.
// 隐性不变量：同一账号若同时收到定时巡检与 Web/QQ 手动刷新，后到请求会合流等待正在进行的
// 单次 agy 进程结果并复用其新鲜快照，既不重复拉起 WSL 子进程，也绝不把正常账号标成 busy/stale。
type Runner struct {
	Exec Executor
	Now  func() time.Time

	mu       sync.Mutex
	inFlight map[string]*inflightCall
}

func NewRunner(exec Executor) *Runner {
	if exec == nil {
		exec = WSLExecutor{}
	}
	return &Runner{
		Exec:     exec,
		Now:      time.Now,
		inFlight: make(map[string]*inflightCall),
	}
}

func NodeIDForProfile(profileID string) string {
	return NodeIDPrefix + strings.TrimSpace(strings.ToLower(profileID))
}

func ProfileHomeDir(root, profileID string) string {
	r := strings.TrimRight(strings.TrimSpace(root), "/")
	if r == "" {
		r = "/var/lib/agy-profiles"
	}
	return path.Join(r, strings.TrimSpace(strings.ToLower(profileID)))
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

// MatchingProfiles returns enabled WSL profiles targeted by targetNodeID ("all", "wsl_<id>", or "<id>").
func MatchingProfiles(cfg model.WSLSettings, targetNodeID string) []model.WSLProfile {
	if !cfg.Enabled {
		return nil
	}
	target := strings.TrimSpace(strings.ToLower(targetNodeID))
	out := make([]model.WSLProfile, 0, len(cfg.Profiles))
	for _, p := range cfg.Profiles {
		if !p.Enabled || strings.TrimSpace(p.ID) == "" {
			continue
		}
		if target == "" || target == "all" || target == NodeIDForProfile(p.ID) || target == strings.ToLower(p.ID) {
			out = append(out, p)
		}
	}
	return out
}

// Diagnose inspects WSL distro reachability, agy version, and each profile's local auth footprint.
func (r *Runner) Diagnose(ctx context.Context, cfg model.WSLSettings) RuntimeStatus {
	now := r.Now()
	st := RuntimeStatus{
		Enabled:      cfg.Enabled,
		Distro:       cfg.Distro,
		BinaryPath:   cfg.BinaryPath,
		ProfilesRoot: cfg.ProfilesRoot,
		CheckedAt:    now.UTC().Format(time.RFC3339),
		Profiles:     make([]ProfileStatus, 0, len(cfg.Profiles)),
	}
	for _, p := range cfg.Profiles {
		st.Profiles = append(st.Profiles, ProfileStatus{
			ID:      p.ID,
			NodeID:  NodeIDForProfile(p.ID),
			Email:   p.Email,
			Label:   profileDisplayLabel(p),
			Tier:    p.Tier,
			Enabled: p.Enabled,
			HomeDir: ProfileHomeDir(cfg.ProfilesRoot, p.ID),
		})
	}

	probeCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	// 1. Check distro + agy version
	verRes := r.Exec.Run(probeCtx, cfg.Distro, cfg.BinaryPath, "--version")
	if verRes.Err != nil {
		// Distinguish distro failure from missing binary by testing /bin/true
		ping := r.Exec.Run(probeCtx, cfg.Distro, "/bin/true")
		if ping.Err != nil {
			st.Error = fmt.Sprintf("无法连接 WSL 发行版 %q：%s", cfg.Distro, compactErr(ping.Stderr, ping.Err))
			return st
		}
		st.DistroReady = true
		st.Error = fmt.Sprintf("WSL 中未找到可执行文件 %s（%s）", cfg.BinaryPath, compactErr(verRes.Stderr, verRes.Err))
		return st
	}
	st.DistroReady = true
	st.BinaryReady = true
	st.AgyVersion = firstNonEmptyLine(verRes.Stdout)

	// 2. Check authentication readiness via official `agy login --status` per isolated profile
	for i := range st.Profiles {
		p := &st.Profiles[i]
		homeDir := p.HomeDir
		chk := r.Exec.Run(
			probeCtx,
			cfg.Distro,
			"/usr/bin/env",
			"HOME="+homeDir,
			"XDG_CONFIG_HOME="+path.Join(homeDir, ".config"),
			"XDG_CACHE_HOME="+path.Join(homeDir, ".cache"),
			"XDG_DATA_HOME="+path.Join(homeDir, ".local", "share"),
			"NO_COLOR=1",
			cfg.BinaryPath,
			"login",
			"--status",
		)
		combined := strings.ToLower(chk.Stdout + "\n" + chk.Stderr)
		if chk.Err == nil && chk.ExitCode == 0 && !strings.Contains(combined, "not signed in") && !strings.Contains(combined, "please sign in") {
			p.Authenticated = true
		}
	}
	return st
}

// RefreshProfile runs `agy usage --json` for a single isolated WSL profile and translates it to a Hub ReportRequest.
func (r *Runner) RefreshProfile(ctx context.Context, cfg model.WSLSettings, p model.WSLProfile, commandID string) ProfileRefreshResult {
	nodeID := NodeIDForProfile(p.ID)
	nodeLabel := "WSL · " + profileDisplayLabel(p)

	r.mu.Lock()
	if existing, ok := r.inFlight[p.ID]; ok {
		r.mu.Unlock()
		select {
		case <-existing.done:
			cp := existing.res
			cp.Report.CommandID = commandID
			return cp
		case <-ctx.Done():
			freshFalse := false
			return ProfileRefreshResult{
				Profile: p,
				NodeID:  nodeID,
				Report: model.ReportRequest{
					NodeID:        nodeID,
					NodeLabel:     nodeLabel,
					CollectorType: CollectorTypeWSL,
					Account: model.ReportAccountInput{
						Email:           p.Email,
						Label:           profileDisplayLabel(p),
						Tier:            p.Tier,
						BillingResetDay: p.BillingResetDay,
					},
					Coding: &model.ReportCodingInput{
						Source:      SourceAgyCLI,
						Fresh:       &freshFalse,
						FreshStatus: "timeout",
						StaleReason: "等待并发 WSL 采集完成超时",
					},
					CommandID: commandID,
				},
				Fresh:   false,
				Message: "等待并发采集超时",
			}
		}
	}
	call := &inflightCall{done: make(chan struct{})}
	r.inFlight[p.ID] = call
	r.mu.Unlock()

	result := r.executeRefreshProfile(ctx, cfg, p, commandID, nodeID, nodeLabel)
	call.res = result

	r.mu.Lock()
	delete(r.inFlight, p.ID)
	r.mu.Unlock()
	close(call.done)

	return result
}

func (r *Runner) executeRefreshProfile(ctx context.Context, cfg model.WSLSettings, p model.WSLProfile, commandID, nodeID, nodeLabel string) ProfileRefreshResult {
	start := r.Now()
	baseReport := model.ReportRequest{
		NodeID:        nodeID,
		NodeLabel:     nodeLabel,
		CollectorType: CollectorTypeWSL,
		Account: model.ReportAccountInput{
			Email:           p.Email,
			Label:           profileDisplayLabel(p),
			Tier:            p.Tier,
			BillingResetDay: p.BillingResetDay,
		},
		CommandID: commandID,
	}

	timeoutSec := cfg.TimeoutSeconds
	if timeoutSec < 5 {
		timeoutSec = 35
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	homeDir := ProfileHomeDir(cfg.ProfilesRoot, p.ID)
	res := r.Exec.Run(
		runCtx,
		cfg.Distro,
		"/usr/bin/env",
		"HOME="+homeDir,
		"XDG_CONFIG_HOME="+path.Join(homeDir, ".config"),
		"XDG_CACHE_HOME="+path.Join(homeDir, ".cache"),
		"XDG_DATA_HOME="+path.Join(homeDir, ".local", "share"),
		"NO_COLOR=1",
		cfg.BinaryPath,
		"usage",
		"--json",
	)
	durMs := r.Now().Sub(start).Milliseconds()

	parsed := ParseUsageOutput(res.Stdout, res.Stderr, res.Err, r.Now())
	if parsed.Email != "" && baseReport.Account.Email == "" {
		baseReport.Account.Email = parsed.Email
	}
	if parsed.Tier != "" {
		baseReport.Account.Tier = parsed.Tier
	}
	baseReport.RawExcerpt = parsed.RawExcerpt

	if !parsed.Fresh {
		freshFalse := false
		reason := parsed.ErrorReason
		if reason == "" {
			reason = "WSL agy usage 未返回有效额度"
		}
		if parsed.NeedsLogin {
			reason = fmt.Sprintf("WSL 实例未登录，请运行 wsl-agy.ps1 login %s", p.ID)
		}
		baseReport.Coding = &model.ReportCodingInput{
			Source:      SourceAgyCLI,
			Fresh:       &freshFalse,
			FreshStatus: parsed.FreshStatus,
			StaleReason: reason,
		}
		return ProfileRefreshResult{
			Profile:    p,
			NodeID:     nodeID,
			Report:     baseReport,
			Fresh:      false,
			NeedsLogin: parsed.NeedsLogin,
			DurationMs: durMs,
			Message:    reason,
		}
	}

	freshTrue := true
	coding := &model.ReportCodingInput{
		RemainingPct:       parsed.RemainingPct,
		WeeklyRemainingPct: parsed.WeeklyRemainingPct,
		ResetAt:            parsed.ResetAt,
		CooldownMinutes:    parsed.CooldownMinutes,
		WeeklyResetAt:      parsed.WeeklyResetAt,
		WeeklyCooldownMinutes: parsed.WeeklyCooldownMinutes,
		Models:             parsed.Models,
		Source:             SourceAgyCLI,
		Fresh:              &freshTrue,
		FreshStatus:        "fresh",
	}
	baseReport.Coding = coding
	return ProfileRefreshResult{
		Profile:    p,
		NodeID:     nodeID,
		Report:     baseReport,
		Fresh:      true,
		DurationMs: durMs,
		Message:    fmt.Sprintf("WSL agy 同步成功 (%dms)", durMs),
	}
}

// RefreshProfiles concurrently refreshes all matching enabled WSL profiles (up to 3 in parallel).
func (r *Runner) RefreshProfiles(ctx context.Context, cfg model.WSLSettings, targetNodeID, commandID string) []ProfileRefreshResult {
	targets := MatchingProfiles(cfg, targetNodeID)
	if len(targets) == 0 {
		return nil
	}
	results := make([]ProfileRefreshResult, len(targets))
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	for i, prof := range targets {
		wg.Add(1)
		go func(idx int, p model.WSLProfile) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = r.RefreshProfile(ctx, cfg, p, commandID)
		}(i, prof)
	}
	wg.Wait()
	return results
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t != "" {
			return t
		}
	}
	return ""
}

func compactErr(stderr string, err error) string {
	if line := firstNonEmptyLine(stderr); line != "" {
		if len(line) > 120 {
			return line[:120] + "…"
		}
		return line
	}
	if err != nil {
		return err.Error()
	}
	return "unknown error"
}
