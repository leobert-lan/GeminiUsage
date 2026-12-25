// Package model defines the core domain contracts shared across the Jetson Hub,
// Chrome Profile collectors (Architecture B), and future Electron/CLI collectors (Architecture A).
//
// 典型上报契约样例 (ReportRequest -> POST /api/report):
//
//	{
//	  "nodeId": "office-pc-profile1",
//	  "nodeLabel": "办公电脑 · 主号",
//	  "collectorType": "chrome_extension",
//	  "account": {
//	    "email": "alice@gmail.com",
//	    "label": "主号 · 开发主力",
//	    "tier": "ai_pro",
//	    "billingResetDay": 15
//	  },
//	  "coding": {
//	    "status": "ready",
//	    "remainingPct": 82,
//	    "weeklyRemainingPct": 65,
//	    "windowHours": 5,
//	    "resetAt": "2026-12-25T07:00:00Z",
//	    "models": [
//	      {"name": "Gemini Neon", "remainingPct": 82, "resetText": "3h 10m"}
//	    ],
//	    "source": "antigravity_web"
//	  },
//	  "video": {
//	    "remaining": 840,
//	    "monthlyTotal": 1000,
//	    "resetDate": "2027-01-15",
//	    "source": "flow_web"
//	  },
//	  "commandId": "cmd_1735100000_1",
//	  "rawExcerpt": "Gemini Neon 82% remaining · Resets in 3h 10m"
//	}
//
// 概念边界与哨兵值约定：
//   - CodingQuota.WeeklyRemainingPct == -1 表示“未采集到周上限余量”，调度模型按默认充裕处理。
//   - VideoQuota.Remaining == -1（仅上报体中）表示本次上报不含视频积分字段，合并时保留旧值。
//   - CodingQuota.ResetAt 为空字符串表示当前无冷却倒计时；若已早于 now，调度引擎动态视为回满。
package model

import "time"

const SchemaVersion = 2

type TierPreset struct {
	ID                       string  `json:"id"`
	Name                     string  `json:"name"`
	ShortName                string  `json:"shortName"`
	MonthlyVideoCredits      int     `json:"monthlyVideoCredits"`
	DefaultCodingWindowHours int     `json:"defaultCodingWindowHours"`
	CodingTierBonus          float64 `json:"codingTierBonus"`
}

var TierPresets = map[string]TierPreset{
	"ai_pro": {
		ID:                       "ai_pro",
		Name:                     "Google AI Pro",
		ShortName:                "AI Pro",
		MonthlyVideoCredits:      1000,
		DefaultCodingWindowHours: 5,
		CodingTierBonus:          10,
	},
	"ai_ultra": {
		ID:                       "ai_ultra",
		Name:                     "Google AI Ultra",
		ShortName:                "AI Ultra",
		MonthlyVideoCredits:      25000,
		DefaultCodingWindowHours: 5,
		CodingTierBonus:          15,
	},
	"free": {
		ID:                       "free",
		Name:                     "Free / Standard",
		ShortName:                "Free",
		MonthlyVideoCredits:      0,
		DefaultCodingWindowHours: 24,
		CodingTierBonus:          0,
	},
}

func GetTierPreset(tier string) TierPreset {
	if p, ok := TierPresets[tier]; ok {
		return p
	}
	return TierPresets["ai_pro"]
}

type ModelQuotaItem struct {
	Name         string `json:"name"`
	RemainingPct int    `json:"remainingPct"`
	ResetText    string `json:"resetText,omitempty"`
}

type CodingQuota struct {
	Status             string           `json:"status"` // "ready" | "low" | "cooldown"
	RemainingPct       int              `json:"remainingPct"`
	WeeklyRemainingPct int              `json:"weeklyRemainingPct"` // -1 means unknown/not reported
	WindowHours        int              `json:"windowHours"`
	ResetAt            string           `json:"resetAt,omitempty"`    // RFC3339
	LastUsedAt         string           `json:"lastUsedAt,omitempty"` // RFC3339
	LastSyncedAt       string           `json:"lastSyncedAt,omitempty"`
	Models             []ModelQuotaItem `json:"models,omitempty"`
	Source             string           `json:"source,omitempty"` // "manual" | "antigravity_web" | "cli"
}

type VideoQuota struct {
	Remaining    int    `json:"remaining"`
	MonthlyTotal int    `json:"monthlyTotal"`
	ResetDate    string `json:"resetDate,omitempty"` // YYYY-MM-DD
	LastSyncedAt string `json:"lastSyncedAt,omitempty"`
	Source       string `json:"source,omitempty"` // "manual" | "flow_web"
}

type Account struct {
	ID              string      `json:"id"`
	Label           string      `json:"label"`
	Email           string      `json:"email"`
	Tier            string      `json:"tier"` // "ai_pro" | "ai_ultra" | "free"
	BillingResetDay int         `json:"billingResetDay"`
	Notes           string      `json:"notes,omitempty"`
	LastNodeID      string      `json:"lastNodeId,omitempty"`
	LastRawExcerpt  string      `json:"lastRawExcerpt,omitempty"`
	Coding          CodingQuota `json:"coding"`
	Video           VideoQuota  `json:"video"`
}

type CollectorNode struct {
	NodeID           string `json:"nodeId"`
	Label            string `json:"label"`
	CollectorType    string `json:"collectorType"` // "chrome_extension" | "electron" | "cli"
	AccountEmail     string `json:"accountEmail,omitempty"`
	LastSeenAt       string `json:"lastSeenAt"`
	LastReportAt     string `json:"lastReportAt,omitempty"`
	LastStatus       string `json:"lastStatus,omitempty"`
	LastMessage      string `json:"lastMessage,omitempty"`
	PendingCommandID string `json:"pendingCommandId,omitempty"`
	Online           bool   `json:"online"` // Computed at read time (seen within 3 min)
}

type RemoteCommand struct {
	ID           string            `json:"id"`
	TargetNodeID string            `json:"targetNodeId"` // "all" or specific nodeId
	Action       string            `json:"action"`       // "refresh_now"
	Reason       string            `json:"reason,omitempty"`
	CreatedAt    string            `json:"createdAt"`
	ExpiresAt    string            `json:"expiresAt"`
	AckedBy      map[string]string `json:"ackedBy,omitempty"` // nodeId -> status
}

type ResetEvent struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	Title       string `json:"title"`
	Link        string `json:"link,omitempty"`
	PublishedAt string `json:"publishedAt"`
	DetectedAt  string `json:"detectedAt"`
	Notified    bool   `json:"notified"`
}

type SentinelState struct {
	LastCheckAt  string       `json:"lastCheckAt,omitempty"`
	LastStatus   string       `json:"lastStatus,omitempty"`
	HolidayAlert string       `json:"holidayAlert,omitempty"`
	RecentEvents []ResetEvent `json:"recentEvents,omitempty"`
}

type BarkConfig struct {
	Enabled   bool   `json:"enabled"`
	ServerURL string `json:"serverUrl"` // e.g. https://api.day.app/<device_key>
	Group     string `json:"group,omitempty"`
}

type NtfyConfig struct {
	Enabled   bool   `json:"enabled"`
	TopicURL  string `json:"topicUrl"` // e.g. https://ntfy.sh/my-secret-topic
	AuthToken string `json:"authToken,omitempty"`
}

// OneBotConfig targets OneBot v11 HTTP APIs (NapCat / Lagrange / LLOneBot) for QQ bots.
type OneBotConfig struct {
	Enabled     bool   `json:"enabled"`
	APIBaseURL  string `json:"apiBaseUrl"` // e.g. http://127.0.0.1:3000
	AccessToken string `json:"accessToken,omitempty"`
	TargetType  string `json:"targetType"` // "private" | "group"
	TargetID    int64  `json:"targetId"`   // QQ number or Group ID
}

type WebhookConfig struct {
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`
}

type NotifySettings struct {
	Bark               BarkConfig    `json:"bark"`
	Ntfy               NtfyConfig    `json:"ntfy"`
	OneBot             OneBotConfig  `json:"onebot"`
	Webhook            WebhookConfig `json:"webhook"`
	NotifyOnReset      bool          `json:"notifyOnReset"`
	NotifyOnExpiring   bool          `json:"notifyOnExpiring"`
	NotifyOnRemoteDone bool          `json:"notifyOnRemoteDone"`
}

type SentinelSettings struct {
	Enabled         bool     `json:"enabled"`
	IntervalMinutes int      `json:"intervalMinutes"`
	FeedURLs        []string `json:"feedUrls"`
}

type Settings struct {
	VeoLiteCost       int              `json:"veoLiteCost"`
	VeoQualityCost    int              `json:"veoQualityCost"`
	ExpiryWarningDays int              `json:"expiryWarningDays"`
	Notify            NotifySettings   `json:"notify"`
	Sentinel          SentinelSettings `json:"sentinel"`
}

type StoreData struct {
	Version   int                       `json:"version"`
	Revision  int64                     `json:"revision"`
	UpdatedAt string                    `json:"updatedAt"`
	Accounts  []Account                 `json:"accounts"`
	Nodes     map[string]*CollectorNode `json:"nodes"`
	Commands  []RemoteCommand           `json:"commands"`
	Sentinel  SentinelState             `json:"sentinel"`
	Settings  Settings                  `json:"settings"`
}

// ReportAccountInput is the optional account descriptor inside POST /api/report.
type ReportAccountInput struct {
	ID              string `json:"id,omitempty"`
	Email           string `json:"email"`
	Label           string `json:"label,omitempty"`
	Tier            string `json:"tier,omitempty"`
	BillingResetDay int    `json:"billingResetDay,omitempty"`
}

type ReportCodingInput struct {
	Status             string           `json:"status,omitempty"`
	RemainingPct       *int             `json:"remainingPct,omitempty"`
	WeeklyRemainingPct *int             `json:"weeklyRemainingPct,omitempty"`
	WindowHours        int              `json:"windowHours,omitempty"`
	ResetAt            string           `json:"resetAt,omitempty"`
	CooldownMinutes    *int             `json:"cooldownMinutes,omitempty"`
	Models             []ModelQuotaItem `json:"models,omitempty"`
	Source             string           `json:"source,omitempty"`
}

type ReportVideoInput struct {
	Remaining    *int   `json:"remaining,omitempty"`
	MonthlyTotal *int   `json:"monthlyTotal,omitempty"`
	ResetDate    string `json:"resetDate,omitempty"`
	Source       string `json:"source,omitempty"`
}

type ReportRequest struct {
	NodeID        string             `json:"nodeId"`
	NodeLabel     string             `json:"nodeLabel,omitempty"`
	CollectorType string             `json:"collectorType,omitempty"`
	Account       ReportAccountInput `json:"account"`
	Coding        *ReportCodingInput `json:"coding,omitempty"`
	Video         *ReportVideoInput  `json:"video,omitempty"`
	CommandID     string             `json:"commandId,omitempty"`
	RawExcerpt    string             `json:"rawExcerpt,omitempty"`
}

func DefaultSettings() Settings {
	return Settings{
		VeoLiteCost:       10,
		VeoQualityCost:    50,
		ExpiryWarningDays: 7,
		Notify: NotifySettings{
			Bark:               BarkConfig{Group: "GeminiUsage"},
			OneBot:             OneBotConfig{TargetType: "private"},
			NotifyOnReset:      true,
			NotifyOnExpiring:   true,
			NotifyOnRemoteDone: false,
		},
		Sentinel: SentinelSettings{
			Enabled:         true,
			IntervalMinutes: 30,
			FeedURLs: []string{
				"https://www.reddit.com/r/google_antigravity/new/.rss",
			},
		},
	}
}

func DefaultStoreData(now time.Time) StoreData {
	return StoreData{
		Version:   SchemaVersion,
		Revision:  1,
		UpdatedAt: now.UTC().Format(time.RFC3339),
		Accounts:  []Account{},
		Nodes:     map[string]*CollectorNode{},
		Commands:  []RemoteCommand{},
		Sentinel:  SentinelState{},
		Settings:  DefaultSettings(),
	}
}
