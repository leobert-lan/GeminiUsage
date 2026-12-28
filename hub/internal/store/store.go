// Package store provides concurrency-safe, atomic-write JSON persistence for the Jetson Hub.
//
// 落盘不变量：
//   - 每次写入先写同目录临时文件再 os.Rename 覆盖，确保 Jetson 突然断电时不会损坏数据文件。
//   - Revision 单调递增，用于 HTTP ETag / 304 缓存判断，减少 Tailscale 移动网络流量。
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gemini-usage-hub/internal/model"
)

const (
	NodeOnlineWindow = 3 * time.Minute
	CommandTTL       = 10 * time.Minute
	MaxStoredCmds    = 20
	MaxStoredEvents  = 15
)

type Store struct {
	mu   sync.RWMutex
	path string
	data model.StoreData
}

func Open(filePath string) (*Store, error) {
	s := &Store{
		path: filePath,
		data: model.DefaultStoreData(time.Now()),
	}

	raw, err := os.ReadFile(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if err := s.persistLocked(); err != nil {
				return nil, err
			}
			return s, nil
		}
		return nil, err
	}

	var loaded model.StoreData
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return nil, fmt.Errorf("parse store json: %w", err)
	}
	s.data = normalizeStoreData(loaded)
	return s, nil
}

func normalizeStoreData(d model.StoreData) model.StoreData {
	if d.Version == 0 {
		d.Version = model.SchemaVersion
	}
	if d.Revision < 1 {
		d.Revision = 1
	}
	if d.Accounts == nil {
		d.Accounts = []model.Account{}
	}
	if d.Nodes == nil {
		d.Nodes = map[string]*model.CollectorNode{}
	}
	if d.Commands == nil {
		d.Commands = []model.RemoteCommand{}
	}
	def := model.DefaultSettings()
	if d.Settings.VeoLiteCost <= 0 {
		d.Settings.VeoLiteCost = def.VeoLiteCost
	}
	if d.Settings.VeoQualityCost <= 0 {
		d.Settings.VeoQualityCost = def.VeoQualityCost
	}
	if d.Settings.ExpiryWarningDays <= 0 {
		d.Settings.ExpiryWarningDays = def.ExpiryWarningDays
	}
	if d.Settings.Sentinel.IntervalMinutes <= 0 {
		d.Settings.Sentinel.IntervalMinutes = def.Sentinel.IntervalMinutes
	}
	if d.Settings.Sentinel.FeedURLs == nil {
		d.Settings.Sentinel.FeedURLs = []string{}
	}
	if d.Settings.Notify.QQBot.TargetType == "" {
		d.Settings.Notify.QQBot.TargetType = "c2c"
	}
	if d.Settings.Notify.OneBot.TargetType == "" {
		d.Settings.Notify.OneBot.TargetType = "private"
	}
	d.Settings.WSL = normalizeWSLSettings(d.Settings.WSL)
	d.Settings.Flow = normalizeFlowSettings(d.Settings.Flow)
	return d
}

func normalizeFlowSettings(f model.FlowSettings) model.FlowSettings {
	def := model.DefaultSettings().Flow
	f.ChromePath = strings.TrimSpace(f.ChromePath)
	f.ProfilesDir = strings.TrimSpace(f.ProfilesDir)
	f.TargetURL = strings.TrimSpace(f.TargetURL)
	if f.TargetURL == "" {
		f.TargetURL = def.TargetURL
	}
	if f.IntervalHours < 0 || f.IntervalHours > 168 {
		f.IntervalHours = def.IntervalHours
	}
	if f.ActiveStartHour < 0 || f.ActiveStartHour > 23 {
		f.ActiveStartHour = def.ActiveStartHour
	}
	if f.ActiveEndHour < 0 || f.ActiveEndHour > 24 {
		f.ActiveEndHour = def.ActiveEndHour
	}
	if f.ActiveStartHour == 0 && f.ActiveEndHour == 0 {
		f.ActiveStartHour = def.ActiveStartHour
		f.ActiveEndHour = def.ActiveEndHour
	}
	if f.TimeoutSeconds < 10 || f.TimeoutSeconds > 120 {
		f.TimeoutSeconds = def.TimeoutSeconds
	}
	return f
}

func normalizeWSLSettings(w model.WSLSettings) model.WSLSettings {
	def := model.DefaultSettings().WSL
	w.Distro = strings.TrimSpace(w.Distro)
	if w.Distro == "" {
		w.Distro = def.Distro
	}
	w.BinaryPath = strings.TrimSpace(w.BinaryPath)
	if w.BinaryPath == "" {
		w.BinaryPath = def.BinaryPath
	}
	w.ProfilesRoot = strings.TrimRight(strings.TrimSpace(w.ProfilesRoot), "/")
	if w.ProfilesRoot == "" {
		w.ProfilesRoot = def.ProfilesRoot
	}
	if w.IntervalMinutes < 0 {
		w.IntervalMinutes = def.IntervalMinutes
	}
	if w.ActiveStartHour < 0 || w.ActiveStartHour > 23 {
		w.ActiveStartHour = def.ActiveStartHour
	}
	if w.ActiveEndHour < 0 || w.ActiveEndHour > 24 {
		w.ActiveEndHour = def.ActiveEndHour
	}
	if w.ActiveStartHour == 0 && w.ActiveEndHour == 0 {
		w.ActiveStartHour = def.ActiveStartHour
		w.ActiveEndHour = def.ActiveEndHour
	}
	if w.TimeoutSeconds < 5 || w.TimeoutSeconds > 180 {
		w.TimeoutSeconds = def.TimeoutSeconds
	}
	if w.Profiles == nil {
		w.Profiles = []model.WSLProfile{}
	}
	seen := make(map[string]bool, len(w.Profiles))
	cleaned := make([]model.WSLProfile, 0, len(w.Profiles))
	for _, p := range w.Profiles {
		id := sanitizeWSLProfileID(p.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		p.ID = id
		p.Email = strings.TrimSpace(strings.ToLower(p.Email))
		p.Label = strings.TrimSpace(p.Label)
		if p.Tier != "" {
			p.Tier = model.GetTierPreset(p.Tier).ID
		} else {
			p.Tier = "ai_pro"
		}
		if p.BillingResetDay < 0 || p.BillingResetDay > 31 {
			p.BillingResetDay = 0
		}
		cleaned = append(cleaned, p)
	}
	w.Profiles = cleaned
	return w
}

func sanitizeWSLProfileID(raw string) string {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isAutoNodeLabel matches auto-generated extension node IDs like "pc_y90vkt"
// so they are never used as human-facing account names when an email is available.
func isAutoNodeLabel(s string) bool {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "pc_") || len(s) < 6 || len(s) > 12 {
		return false
	}
	for _, r := range s[3:] {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

func deriveAccountLabel(explicitLabel, email, fallback string) string {
	explicitLabel = strings.TrimSpace(explicitLabel)
	if explicitLabel != "" && !isAutoNodeLabel(explicitLabel) {
		return explicitLabel
	}
	if email != "" {
		if at := strings.IndexByte(email, '@'); at > 0 {
			return email[:at]
		}
		return email
	}
	fallback = strings.TrimSpace(fallback)
	if fallback != "" {
		return fallback
	}
	return "未命名账号"
}

func deriveCodingStatus(remPct, weekPct int) string {
	if remPct < 0 && weekPct < 0 {
		return "unknown"
	}
	if remPct == 0 || weekPct == 0 {
		return "cooldown"
	}
	if (remPct >= 0 && remPct <= 30) || (weekPct >= 0 && weekPct <= 20) {
		return "low"
	}
	return "ready"
}

func (s *Store) persistLocked() error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	bytes, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, bytes, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) bumpLocked(now time.Time) {
	s.data.Revision++
	s.data.UpdatedAt = now.UTC().Format(time.RFC3339)
}

// Snapshot returns a deep copy of current store data plus computed node online flags.
func (s *Store) Snapshot(now time.Time) (model.StoreData, []model.CollectorNode) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	cp := s.data
	cp.Accounts = append([]model.Account(nil), s.data.Accounts...)
	cp.Commands = append([]model.RemoteCommand(nil), s.data.Commands...)
	cp.Sentinel.RecentEvents = append([]model.ResetEvent(nil), s.data.Sentinel.RecentEvents...)

	nodes := make([]model.CollectorNode, 0, len(s.data.Nodes))
	for _, n := range s.data.Nodes {
		nc := *n
		if ts, err := time.Parse(time.RFC3339, nc.LastSeenAt); err == nil {
			nc.Online = now.Sub(ts) <= NodeOnlineWindow
		}
		nodes = append(nodes, nc)
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Online != nodes[j].Online {
			return nodes[i].Online
		}
		return nodes[i].NodeID < nodes[j].NodeID
	})
	return cp, nodes
}

func (s *Store) Revision() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Revision
}

// DataDir returns the directory holding the persisted hub-state.json file.
func (s *Store) DataDir() string {
	return filepath.Dir(s.path)
}

func (s *Store) Settings() model.Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Settings
}

func (s *Store) UpdateSettings(next model.Settings, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.Settings = next
	s.data = normalizeStoreData(s.data)
	s.bumpLocked(now)
	return s.persistLocked()
}

// BindQQBotTarget atomically binds the first-time QQ Bot owner OpenID.
// Returns (false, nil) if a TargetOpenID is already configured so strangers cannot overwrite it.
func (s *Store) BindQQBotTarget(targetType, openID string, now time.Time) (bool, error) {
	openID = strings.TrimSpace(openID)
	if openID == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(s.data.Settings.Notify.QQBot.TargetOpenID) != "" {
		return false, nil
	}
	if strings.EqualFold(strings.TrimSpace(targetType), "group") {
		s.data.Settings.Notify.QQBot.TargetType = "group"
	} else {
		s.data.Settings.Notify.QQBot.TargetType = "c2c"
	}
	s.data.Settings.Notify.QQBot.TargetOpenID = openID
	s.bumpLocked(now)
	return true, s.persistLocked()
}

func (s *Store) UpsertAccount(acc model.Account, now time.Time) (model.Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	acc.Email = strings.TrimSpace(strings.ToLower(acc.Email))
	acc.Label = deriveAccountLabel(acc.Label, acc.Email, fmt.Sprintf("账号 %d", len(s.data.Accounts)+1))
	preset := model.GetTierPreset(acc.Tier)
	acc.Tier = preset.ID
	if acc.BillingResetDay < 0 || acc.BillingResetDay > 31 {
		acc.BillingResetDay = 0
	}
	if acc.Coding.WindowHours <= 0 {
		acc.Coding.WindowHours = preset.DefaultCodingWindowHours
	}
	acc.Coding.RemainingPct = clampInt(acc.Coding.RemainingPct, -1, 100)
	acc.Coding.WeeklyRemainingPct = clampInt(acc.Coding.WeeklyRemainingPct, -1, 100)
	if acc.Coding.Status == "" || acc.Coding.Status == "ready" || acc.Coding.Status == "low" || acc.Coding.Status == "cooldown" || acc.Coding.Status == "unknown" {
		if acc.Coding.RemainingPct < 0 && acc.Coding.WeeklyRemainingPct < 0 {
			acc.Coding.Status = "unknown"
		} else if acc.Coding.Status == "" {
			acc.Coding.Status = deriveCodingStatus(acc.Coding.RemainingPct, acc.Coding.WeeklyRemainingPct)
		} else if acc.Coding.RemainingPct == 0 || acc.Coding.WeeklyRemainingPct == 0 {
			acc.Coding.Status = "cooldown"
		}
	} else {
		acc.Coding.Status = deriveCodingStatus(acc.Coding.RemainingPct, acc.Coding.WeeklyRemainingPct)
	}
	if acc.Coding.Source == "manual" && (acc.Coding.RemainingPct >= 0 || acc.Coding.WeeklyRemainingPct >= 0) {
		acc.Coding.Stale = false
		acc.Coding.StaleReason = ""
		acc.Coding.LastFreshStatus = "manual"
		acc.Coding.LastAttemptAt = now.UTC().Format(time.RFC3339)
	}
	if acc.Video.Remaining < -1 {
		acc.Video.Remaining = -1
	}
	if acc.Video.MonthlyTotal < 0 {
		acc.Video.MonthlyTotal = 0
	}

	idx := -1
	if acc.ID != "" {
		for i := range s.data.Accounts {
			if s.data.Accounts[i].ID == acc.ID {
				idx = i
				break
			}
		}
	}
	if idx == -1 && acc.Email != "" {
		for i := range s.data.Accounts {
			if s.data.Accounts[i].Email == acc.Email {
				idx = i
				acc.ID = s.data.Accounts[i].ID
				break
			}
		}
	}
	if acc.ID == "" {
		acc.ID = fmt.Sprintf("acc_%d", now.UnixMilli())
	}

	if idx >= 0 {
		s.data.Accounts[idx] = acc
	} else {
		s.data.Accounts = append(s.data.Accounts, acc)
	}
	s.bumpLocked(now)
	return acc, s.persistLocked()
}

func (s *Store) DeleteAccount(id string, now time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Accounts {
		if s.data.Accounts[i].ID == id {
			s.data.Accounts = append(s.data.Accounts[:i], s.data.Accounts[i+1:]...)
			s.bumpLocked(now)
			return true, s.persistLocked()
		}
	}
	return false, nil
}

func (s *Store) QuickAccountAction(id, action string, now time.Time) (*model.Account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.data.Accounts {
		if s.data.Accounts[i].ID != id {
			continue
		}
		acc := &s.data.Accounts[i]
		nowStr := now.UTC().Format(time.RFC3339)
		switch action {
		case "ready":
			acc.Coding.Status = "ready"
			acc.Coding.RemainingPct = 100
			acc.Coding.ResetAt = ""
			acc.Coding.LastSyncedAt = nowStr
			acc.Coding.LastAttemptAt = nowStr
			acc.Coding.Stale = false
			acc.Coding.StaleReason = ""
			acc.Coding.LastFreshStatus = "manual"
		case "low":
			acc.Coding.Status = "low"
			acc.Coding.RemainingPct = 30
			acc.Coding.LastUsedAt = nowStr
			acc.Coding.LastSyncedAt = nowStr
			acc.Coding.LastAttemptAt = nowStr
			acc.Coding.Stale = false
			acc.Coding.StaleReason = ""
			acc.Coding.LastFreshStatus = "manual"
		case "cooldown":
			wh := acc.Coding.WindowHours
			if wh <= 0 {
				wh = 5
			}
			acc.Coding.Status = "cooldown"
			acc.Coding.RemainingPct = 0
			acc.Coding.ResetAt = now.Add(time.Duration(wh) * time.Hour).UTC().Format(time.RFC3339)
			acc.Coding.LastUsedAt = nowStr
			acc.Coding.LastSyncedAt = nowStr
			acc.Coding.LastAttemptAt = nowStr
			acc.Coding.Stale = false
			acc.Coding.StaleReason = ""
			acc.Coding.LastFreshStatus = "manual"
		case "spend_lite":
			cost := s.data.Settings.VeoLiteCost
			if cost <= 0 {
				cost = 10
			}
			if acc.Video.Remaining < 0 {
				acc.Video.Remaining = 0
			} else {
				acc.Video.Remaining = maxInt(0, acc.Video.Remaining-cost)
			}
			acc.Video.LastSyncedAt = nowStr
		case "spend_quality":
			cost := s.data.Settings.VeoQualityCost
			if cost <= 0 {
				cost = 50
			}
			if acc.Video.Remaining < 0 {
				acc.Video.Remaining = 0
			} else {
				acc.Video.Remaining = maxInt(0, acc.Video.Remaining-cost)
			}
			acc.Video.LastSyncedAt = nowStr
		case "reset_video":
			if acc.Video.MonthlyTotal <= 0 {
				acc.Video.MonthlyTotal = model.GetTierPreset(acc.Tier).MonthlyVideoCredits
			}
			acc.Video.Remaining = acc.Video.MonthlyTotal
			acc.Video.LastSyncedAt = nowStr
		default:
			return nil, fmt.Errorf("unknown quick action: %s", action)
		}
		cp := *acc
		s.bumpLocked(now)
		return &cp, s.persistLocked()
	}
	return nil, nil
}

// ApplyReport merges an incoming quota snapshot from any collector (Chrome Extension / Electron / CLI).
func (s *Store) ApplyReport(req model.ReportRequest, now time.Time) (model.Account, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	nowStr := now.UTC().Format(time.RFC3339)
	nodeID := strings.TrimSpace(req.NodeID)
	if nodeID == "" {
		nodeID = "anonymous-node"
	}
	email := strings.TrimSpace(strings.ToLower(req.Account.Email))

	// 1. Update collector node metadata
	node, exists := s.data.Nodes[nodeID]
	if !exists {
		node = &model.CollectorNode{NodeID: nodeID}
		s.data.Nodes[nodeID] = node
	}
	if !node.LabelPinned {
		if req.NodeLabel != "" {
			node.Label = req.NodeLabel
		} else if node.Label == "" {
			node.Label = nodeID
		}
	}
	if req.CollectorType != "" {
		node.CollectorType = req.CollectorType
	} else if node.CollectorType == "" {
		node.CollectorType = "chrome_extension"
	}
	if email != "" {
		node.AccountEmail = email
	}
	node.LastSeenAt = nowStr
	node.LastReportAt = nowStr
	node.LastStatus = "ok"
	node.LastMessage = "上报成功"

	// 2. Match existing account by ID or Email
	idx := -1
	if req.Account.ID != "" {
		for i := range s.data.Accounts {
			if s.data.Accounts[i].ID == req.Account.ID {
				idx = i
				break
			}
		}
	}
	if idx == -1 && email != "" {
		for i := range s.data.Accounts {
			if s.data.Accounts[i].Email == email {
				idx = i
				break
			}
		}
	}
	// 当登录过期/采集失败导致本次上报拿不到邮箱时，回退用该节点上次绑定的邮箱或唯一关联账号定位，避免误建匿名新账号。
	if idx == -1 && email == "" && node.AccountEmail != "" {
		for i := range s.data.Accounts {
			if s.data.Accounts[i].Email == node.AccountEmail {
				idx = i
				break
			}
		}
	}
	if idx == -1 && email == "" && codingStaleOnly(req) {
		matchedIdx := -1
		matchedCnt := 0
		for i := range s.data.Accounts {
			if s.data.Accounts[i].LastNodeID == nodeID {
				matchedIdx = i
				matchedCnt++
			}
		}
		if matchedCnt == 1 {
			idx = matchedIdx
		}
	}

	isNew := idx == -1
	var acc model.Account
	if isNew {
		tier := req.Account.Tier
		if tier == "" {
			tier = "ai_pro"
		}
		preset := model.GetTierPreset(tier)
		label := deriveAccountLabel(req.Account.Label, email, node.Label)
		billingDay := req.Account.BillingResetDay
		if billingDay < 1 || billingDay > 31 {
			billingDay = 0
		}
		// Never fabricate 100% coding or 1000 video credits before real data is captured.
		acc = model.Account{
			ID:              fmt.Sprintf("acc_%d", now.UnixMilli()),
			Label:           label,
			Email:           email,
			Tier:            preset.ID,
			BillingResetDay: billingDay,
			Coding: model.CodingQuota{
				Status:             "unknown",
				RemainingPct:       -1,
				WeeklyRemainingPct: -1,
				WindowHours:        preset.DefaultCodingWindowHours,
			},
			Video: model.VideoQuota{
				Remaining:    -1,
				MonthlyTotal: 0,
			},
		}
	} else {
		acc = s.data.Accounts[idx]
		if req.Account.Tier != "" {
			acc.Tier = model.GetTierPreset(req.Account.Tier).ID
		}
		if acc.Label == "" || isAutoNodeLabel(acc.Label) {
			acc.Label = deriveAccountLabel(req.Account.Label, email, acc.Label)
		}
		if req.Account.BillingResetDay >= 1 && req.Account.BillingResetDay <= 31 {
			acc.BillingResetDay = req.Account.BillingResetDay
		}
	}

	acc.LastNodeID = nodeID
	if req.RawExcerpt != "" {
		if len(req.RawExcerpt) > 1200 {
			acc.LastRawExcerpt = req.RawExcerpt[:1200]
		} else {
			acc.LastRawExcerpt = req.RawExcerpt
		}
	}

	// 3. Merge coding quota
	// 权威来源保护：当账号的编程额度已由本机 WSL 官方 agy CLI 接管（Source == "agy_cli"）时，
	// 忽略来自旧版 Chrome 扩展的 antigravity_web 失败/缓存告警，避免网页弹窗失败污染权威 CLI 数据。
	codingStaleReport := req.Coding != nil && req.Coding.Fresh != nil && !*req.Coding.Fresh
	ignoreStaleWebOverCLI := codingStaleReport &&
		acc.Coding.Source == "agy_cli" &&
		(req.Coding.Source == "antigravity_web" || node.CollectorType == "chrome_extension")
	if req.Coding != nil && !ignoreStaleWebOverCLI {
		if codingStaleReport {
			// 未确认拿到最新数据：严格保留原有历史额度与 LastSyncedAt 不覆盖，仅记录失败状态与原因。
			reason := strings.TrimSpace(req.Coding.StaleReason)
			if reason == "" {
				reason = "未获取到最新额度数据，当前显示为历史缓存"
			}
			acc.Coding.Stale = true
			acc.Coding.StaleReason = reason
			acc.Coding.LastAttemptAt = nowStr
			if req.Coding.FreshStatus != "" {
				acc.Coding.LastFreshStatus = req.Coding.FreshStatus
			} else {
				acc.Coding.LastFreshStatus = "stale"
			}
			if acc.Coding.Source == "" && req.Coding.Source != "" {
				acc.Coding.Source = req.Coding.Source
			}
			node.LastStatus = "warn"
			node.LastMessage = truncateRunes("采集失败（保留缓存）："+reason, 96)
		} else {
			if req.Coding.WindowHours > 0 {
				acc.Coding.WindowHours = req.Coding.WindowHours
			}
			if req.Coding.RemainingPct != nil {
				rem := clampInt(*req.Coding.RemainingPct, -1, 100)
				acc.Coding.RemainingPct = rem
			}
			if req.Coding.WeeklyRemainingPct != nil {
				acc.Coding.WeeklyRemainingPct = clampInt(*req.Coding.WeeklyRemainingPct, -1, 100)
			}

			// Update 5h reset timestamp; clear stale timer when quota recovers without a new timer.
			if req.Coding.CooldownMinutes != nil && *req.Coding.CooldownMinutes > 0 {
				acc.Coding.ResetAt = now.Add(time.Duration(*req.Coding.CooldownMinutes) * time.Minute).UTC().Format(time.RFC3339)
			} else if req.Coding.ResetAt != "" {
				acc.Coding.ResetAt = req.Coding.ResetAt
			} else if req.Coding.RemainingPct != nil && *req.Coding.RemainingPct >= 100 {
				acc.Coding.ResetAt = ""
			}

			// Update weekly reset timestamp; clear stale timer when weekly pool is full without a new timer.
			if req.Coding.WeeklyCooldownMinutes != nil && *req.Coding.WeeklyCooldownMinutes > 0 {
				acc.Coding.WeeklyResetAt = now.Add(time.Duration(*req.Coding.WeeklyCooldownMinutes) * time.Minute).UTC().Format(time.RFC3339)
			} else if req.Coding.WeeklyResetAt != "" {
				acc.Coding.WeeklyResetAt = req.Coding.WeeklyResetAt
			} else if req.Coding.WeeklyRemainingPct != nil && *req.Coding.WeeklyRemainingPct >= 100 {
				acc.Coding.WeeklyResetAt = ""
			}

			if req.Coding.Status != "" {
				acc.Coding.Status = req.Coding.Status
			} else {
				acc.Coding.Status = deriveCodingStatus(acc.Coding.RemainingPct, acc.Coding.WeeklyRemainingPct)
			}
			if acc.Coding.WeeklyRemainingPct == 0 || acc.Coding.RemainingPct == 0 {
				acc.Coding.Status = "cooldown"
			}

			if len(req.Coding.Models) > 0 {
				acc.Coding.Models = req.Coding.Models
			}
			if req.Coding.Source != "" {
				acc.Coding.Source = req.Coding.Source
			}
			acc.Coding.LastSyncedAt = nowStr
			acc.Coding.LastAttemptAt = nowStr
			acc.Coding.Stale = false
			acc.Coding.StaleReason = ""
			if req.Coding.FreshStatus != "" {
				acc.Coding.LastFreshStatus = req.Coding.FreshStatus
			} else {
				acc.Coding.LastFreshStatus = "fresh"
			}
		}
	}

	// 4. Merge video / AI credits quota
	if req.Video != nil {
		if req.Video.MonthlyTotal != nil && *req.Video.MonthlyTotal >= 0 {
			acc.Video.MonthlyTotal = *req.Video.MonthlyTotal
		}
		if req.Video.Remaining != nil && *req.Video.Remaining >= 0 {
			acc.Video.Remaining = *req.Video.Remaining
			if acc.Video.MonthlyTotal <= 0 {
				preset := model.GetTierPreset(acc.Tier)
				if preset.MonthlyVideoCredits >= acc.Video.Remaining {
					acc.Video.MonthlyTotal = preset.MonthlyVideoCredits
				}
			}
			acc.Video.LastSyncedAt = nowStr
		}
		if req.Video.ResetDate != "" {
			acc.Video.ResetDate = req.Video.ResetDate
			if parsed, err := time.Parse("2006-01-02", req.Video.ResetDate); err == nil {
				acc.BillingResetDay = parsed.Day()
			}
		}
		if req.Video.Source != "" {
			acc.Video.Source = req.Video.Source
		}
	}

	if isNew {
		s.data.Accounts = append(s.data.Accounts, acc)
	} else {
		s.data.Accounts[idx] = acc
	}

	// 5. Auto-ack command if commandId was supplied
	if req.CommandID != "" {
		if codingStaleReport && !ignoreStaleWebOverCLI {
			s.ackCommandLocked(req.CommandID, nodeID, "warn", node.LastMessage)
		} else {
			s.ackCommandLocked(req.CommandID, nodeID, "done", "上报已完成")
		}
	}

	s.bumpLocked(now)
	return acc, isNew, s.persistLocked()
}

// EnqueueCommand queues a remote trigger command (e.g. from phone UI) for one or all nodes.
func (s *Store) EnqueueCommand(targetNodeID, action, reason string, now time.Time) (model.RemoteCommand, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if targetNodeID == "" {
		targetNodeID = "all"
	}
	if action == "" {
		action = "refresh_now"
	}

	cmd := model.RemoteCommand{
		ID:           fmt.Sprintf("cmd_%d", now.UnixMilli()),
		TargetNodeID: targetNodeID,
		Action:       action,
		Reason:       reason,
		CreatedAt:    now.UTC().Format(time.RFC3339),
		ExpiresAt:    now.Add(CommandTTL).UTC().Format(time.RFC3339),
		AckedBy:      map[string]string{},
	}

	s.data.Commands = append([]model.RemoteCommand{cmd}, s.data.Commands...)
	if len(s.data.Commands) > MaxStoredCmds {
		s.data.Commands = s.data.Commands[:MaxStoredCmds]
	}
	s.bumpLocked(now)
	return cmd, s.persistLocked()
}

// TouchNode refreshes a collector node's LastSeenAt heartbeat (used by SSE stream keepalive).
func (s *Store) TouchNode(nodeID, label, collectorType, email string, now time.Time) {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	node, exists := s.data.Nodes[nodeID]
	if !exists {
		node = &model.CollectorNode{NodeID: nodeID}
		s.data.Nodes[nodeID] = node
	}
	if !node.LabelPinned {
		if label != "" {
			node.Label = label
		} else if node.Label == "" {
			node.Label = nodeID
		}
	}
	if collectorType != "" {
		node.CollectorType = collectorType
	} else if node.CollectorType == "" {
		node.CollectorType = "chrome_extension"
	}
	if email != "" {
		node.AccountEmail = strings.TrimSpace(strings.ToLower(email))
	}
	node.LastSeenAt = now.UTC().Format(time.RFC3339)
}

// SyncWSLNodes registers/refreshes heartbeats for enabled WSL agy profiles so they remain
// visible as online nodes in the Web UI and QQ "节点" summary without external extension polling.
// Profiles disabled or removed from WSLSettings are removed from the active wsl_agy node registry.
func (s *Store) SyncWSLNodes(cfg model.WSLSettings, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	nowStr := now.UTC().Format(time.RFC3339)
	active := make(map[string]bool, len(cfg.Profiles))

	if cfg.Enabled {
		for _, p := range cfg.Profiles {
			if !p.Enabled || strings.TrimSpace(p.ID) == "" {
				continue
			}
			nodeID := "wsl_" + p.ID
			active[nodeID] = true
			node, exists := s.data.Nodes[nodeID]
			if !exists {
				node = &model.CollectorNode{
					NodeID:        nodeID,
					CollectorType: "wsl_agy",
					LastStatus:    "ok",
					LastMessage:   "WSL 受控实例就绪",
				}
				s.data.Nodes[nodeID] = node
			}
			node.CollectorType = "wsl_agy"
			if !node.LabelPinned {
				lbl := strings.TrimSpace(p.Label)
				if lbl == "" {
					if at := strings.IndexByte(p.Email, '@'); at > 0 {
						lbl = p.Email[:at]
					} else {
						lbl = p.ID
					}
				}
				node.Label = "WSL · " + lbl
			}
			if p.Email != "" {
				node.AccountEmail = strings.TrimSpace(strings.ToLower(p.Email))
			}
			node.LastSeenAt = nowStr
		}
	}

	for id, n := range s.data.Nodes {
		if n.CollectorType == "wsl_agy" && !active[id] {
			delete(s.data.Nodes, id)
		}
	}
}

// RenameNode sets a user-defined display label for an existing collector node and pins it
// so extension heartbeats do not overwrite it. Passing an empty label unpins and falls back to nodeID.
func (s *Store) RenameNode(nodeID, newLabel string, now time.Time) (*model.CollectorNode, error) {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	node, ok := s.data.Nodes[nodeID]
	if !ok {
		return nil, nil
	}
	trimmed := strings.TrimSpace(newLabel)
	if trimmed == "" {
		node.Label = nodeID
		node.LabelPinned = false
	} else {
		node.Label = trimmed
		node.LabelPinned = true
	}
	cp := *node
	if ts, err := time.Parse(time.RFC3339, cp.LastSeenAt); err == nil {
		cp.Online = now.Sub(ts) <= NodeOnlineWindow
	}
	s.bumpLocked(now)
	return &cp, s.persistLocked()
}

// DeleteNode removes a collector node record (e.g. a renamed/orphaned Chrome Profile)
// and clears any dangling Account.LastNodeID reference.
func (s *Store) DeleteNode(nodeID string, now time.Time) (bool, error) {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.data.Nodes[nodeID]; !ok {
		return false, nil
	}
	delete(s.data.Nodes, nodeID)
	for i := range s.data.Accounts {
		if s.data.Accounts[i].LastNodeID == nodeID {
			s.data.Accounts[i].LastNodeID = ""
		}
	}
	s.bumpLocked(now)
	return true, s.persistLocked()
}

// PruneOfflineNodes removes all collector nodes that have exceeded NodeOnlineWindow.
func (s *Store) PruneOfflineNodes(now time.Time) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	deleted := make([]string, 0)
	deletedSet := make(map[string]bool)
	for id, n := range s.data.Nodes {
		online := false
		if ts, err := time.Parse(time.RFC3339, n.LastSeenAt); err == nil {
			online = now.Sub(ts) <= NodeOnlineWindow
		}
		if !online {
			delete(s.data.Nodes, id)
			deleted = append(deleted, id)
			deletedSet[id] = true
		}
	}
	if len(deleted) == 0 {
		return deleted, nil
	}
	sort.Strings(deleted)
	for i := range s.data.Accounts {
		if deletedSet[s.data.Accounts[i].LastNodeID] {
			s.data.Accounts[i].LastNodeID = ""
		}
	}
	s.bumpLocked(now)
	return deleted, s.persistLocked()
}

// PollCommand updates node heartbeat and returns the newest un-acked unexpired command for this node.
func (s *Store) PollCommand(nodeID, label, collectorType, email string, now time.Time) *model.RemoteCommand {
	s.mu.Lock()
	defer s.mu.Unlock()

	nowStr := now.UTC().Format(time.RFC3339)
	node, exists := s.data.Nodes[nodeID]
	if !exists {
		node = &model.CollectorNode{NodeID: nodeID}
		s.data.Nodes[nodeID] = node
	}
	if !node.LabelPinned {
		if label != "" {
			node.Label = label
		} else if node.Label == "" {
			node.Label = nodeID
		}
	}
	if collectorType != "" {
		node.CollectorType = collectorType
	} else if node.CollectorType == "" {
		node.CollectorType = "chrome_extension"
	}
	if email != "" {
		node.AccountEmail = strings.TrimSpace(strings.ToLower(email))
	}
	node.LastSeenAt = nowStr

	for i := range s.data.Commands {
		cmd := &s.data.Commands[i]
		if exp, err := time.Parse(time.RFC3339, cmd.ExpiresAt); err == nil && now.After(exp) {
			continue
		}
		if cmd.TargetNodeID != "all" && cmd.TargetNodeID != nodeID {
			continue
		}
		if _, done := cmd.AckedBy[nodeID]; done {
			// Commands are ordered newest-first; once a newer refresh_now is already acked,
			// older unexpired refresh_now commands are superseded and must not replay.
			if cmd.Action == "refresh_now" {
				break
			}
			continue
		}
		node.PendingCommandID = cmd.ID
		cp := *cmd
		return &cp
	}

	node.PendingCommandID = ""
	return nil
}

func (s *Store) AckCommand(commandID, nodeID, status, message string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ackCommandLocked(commandID, nodeID, status, message)
	s.bumpLocked(now)
	return s.persistLocked()
}

func (s *Store) ackCommandLocked(commandID, nodeID, status, message string) {
	ackedIdx := -1
	ackedAction := ""
	for i := range s.data.Commands {
		if s.data.Commands[i].ID == commandID {
			if s.data.Commands[i].AckedBy == nil {
				s.data.Commands[i].AckedBy = map[string]string{}
			}
			s.data.Commands[i].AckedBy[nodeID] = status
			ackedIdx = i
			ackedAction = s.data.Commands[i].Action
			break
		}
	}
	// Mark all older refresh_now commands as superseded for this node so they never replay.
	if ackedIdx >= 0 && ackedAction == "refresh_now" {
		for j := ackedIdx + 1; j < len(s.data.Commands); j++ {
			older := &s.data.Commands[j]
			if older.Action != "refresh_now" {
				continue
			}
			if older.TargetNodeID != "all" && older.TargetNodeID != nodeID {
				continue
			}
			if older.AckedBy == nil {
				older.AckedBy = map[string]string{}
			}
			if _, exists := older.AckedBy[nodeID]; !exists {
				older.AckedBy[nodeID] = "superseded"
			}
		}
	}
	if node, ok := s.data.Nodes[nodeID]; ok {
		if node.PendingCommandID == commandID {
			node.PendingCommandID = ""
		}
		if status != "" {
			node.LastStatus = status
		}
		if message != "" {
			node.LastMessage = message
		}
	}
}

// RecordSentinelCheck saves newly discovered quota-reset events and returns only brand-new events.
func (s *Store) RecordSentinelCheck(status, holidayAlert string, discovered []model.ResetEvent, now time.Time) ([]model.ResetEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing := make(map[string]bool, len(s.data.Sentinel.RecentEvents))
	for _, ev := range s.data.Sentinel.RecentEvents {
		existing[ev.ID] = true
	}

	fresh := make([]model.ResetEvent, 0)
	for _, ev := range discovered {
		if !existing[ev.ID] {
			existing[ev.ID] = true
			fresh = append(fresh, ev)
		}
	}

	s.data.Sentinel.LastCheckAt = now.UTC().Format(time.RFC3339)
	s.data.Sentinel.LastStatus = status
	s.data.Sentinel.HolidayAlert = holidayAlert
	if len(fresh) > 0 {
		s.data.Sentinel.RecentEvents = append(fresh, s.data.Sentinel.RecentEvents...)
		if len(s.data.Sentinel.RecentEvents) > MaxStoredEvents {
			s.data.Sentinel.RecentEvents = s.data.Sentinel.RecentEvents[:MaxStoredEvents]
		}
		s.bumpLocked(now)
	}
	return fresh, s.persistLocked()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func codingStaleOnly(req model.ReportRequest) bool {
	return req.Coding != nil && req.Coding.Fresh != nil && !*req.Coding.Fresh
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}
