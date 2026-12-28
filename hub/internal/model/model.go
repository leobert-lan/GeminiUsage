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
//   - CodingQuota.Status == "unknown" 或 RemainingPct == -1 表示“尚未采集到 5h 编程额度”，不参与推荐排序，绝不伪造为 100%。
//   - CodingQuota.WeeklyRemainingPct == -1 表示“未采集到周总额度（Weekly limit）”。
//   - CodingQuota.Stale == true 表示“最近一次采集未能确认拿到最新数据（如弹窗 loading 超时、RPC 失败或登录过期）”，
//     此时 RemainingPct / WeeklyRemainingPct / LastSyncedAt 严格保留上一次确认可信的历史缓存，绝不覆写洗白，
//     由 StaleReason 与 LastAttemptAt 记录本次失败原因与尝试时间，供 Web 看板与 QQ 醒目标注。
//   - VideoQuota.Remaining == -1 表示“尚未采集到 AI/视频积分”，不触发临期清零预警，绝不伪造为满额。
//   - CodingQuota.ResetAt / WeeklyResetAt 为空字符串表示当前无重置倒计时；若早于 now，调度引擎动态视为回满。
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
	Name               string `json:"name"`
	RemainingPct       int    `json:"remainingPct"`                 // 5h window remaining (-1 if unknown)
	WeeklyRemainingPct *int   `json:"weeklyRemainingPct,omitempty"` // nil if unknown; 0..100 if known
	ResetText          string `json:"resetText,omitempty"`
	WeeklyResetText    string `json:"weeklyResetText,omitempty"`
}

type CodingQuota struct {
	Status             string           `json:"status"`             // "unknown" | "ready" | "low" | "cooldown"
	RemainingPct       int              `json:"remainingPct"`       // -1 means unknown/not captured; 0..100 when known
	WeeklyRemainingPct int              `json:"weeklyRemainingPct"` // -1 means unknown/not captured; 0..100 when known
	WindowHours        int              `json:"windowHours"`
	ResetAt            string           `json:"resetAt,omitempty"`       // RFC3339 (5h window reset)
	WeeklyResetAt      string           `json:"weeklyResetAt,omitempty"` // RFC3339 (Weekly pool reset)
	LastUsedAt         string           `json:"lastUsedAt,omitempty"`    // RFC3339
	LastSyncedAt       string           `json:"lastSyncedAt,omitempty"`  // RFC3339 (last confirmed fresh sync)
	LastAttemptAt      string           `json:"lastAttemptAt,omitempty"` // RFC3339 (last capture attempt, fresh or failed)
	Stale              bool             `json:"stale,omitempty"`         // true when latest capture failed/stale; old values preserved
	StaleReason        string           `json:"staleReason,omitempty"`
	LastFreshStatus    string           `json:"lastFreshStatus,omitempty"`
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

// CollectorNode represents one registered Chrome Profile / CLI / Electron collector.
// LabelPinned 为 true 表示用户在总端管理页显式改名，后续扩展心跳或上报不得将其覆盖回旧名称。
type CollectorNode struct {
	NodeID           string `json:"nodeId"`
	Label            string `json:"label"`
	LabelPinned      bool   `json:"labelPinned,omitempty"`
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

// QQBotConfig targets Tencent Official QQ Bot OpenAPI v2 (q.qq.com/qqbot/openclaw)
// using OAuth2 AppID/AppSecret, outbound WebSocket Gateway (GROUP_AND_C2C_EVENT),
// and REST v2 messaging without requiring NapCat, a secondary QQ account, or a public domain.
//
// 概念约定：
//   - TargetOpenID 为空时处于「待绑定」状态：在 QQ 给机器人发送「绑定」后由总端原子写入，
//     绑定后仅响应已绑定的 user_openid / group_openid，防止陌生人触发远程采集。
//   - APIBaseURL 留空默认使用 https://api.sgroup.qq.com。
type QQBotConfig struct {
	Enabled      bool   `json:"enabled"`
	AppID        string `json:"appId"`
	AppSecret    string `json:"appSecret,omitempty"`
	TargetType   string `json:"targetType"`             // "c2c" (default, private chat) | "group"
	TargetOpenID string `json:"targetOpenId,omitempty"` // Bound user_openid or group_openid
	APIBaseURL   string `json:"apiBaseUrl,omitempty"`   // Optional override (e.g. sandbox)
}

// OneBotConfig targets legacy OneBot v11 HTTP APIs (NapCat / Lagrange / LLOneBot).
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
	QQBot              QQBotConfig   `json:"qqbot"`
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

// WSLProfile 描述一个隔离在本地 WSL2 发行版中的官方 agy CLI 受控账号实例。
// 每个账号独占一个 Linux HOME 目录（<ProfilesRoot>/<ID>），
// 在无桌面钥匙串守护进程的无头 Linux 环境下，agy 会自动将 OAuth 凭据落盘到 $HOME/.gemini/。
type WSLProfile struct {
	ID              string `json:"id"`                        // 仅含字母、数字、下划线或连字符，如 "leo"
	Label           string `json:"label,omitempty"`           // 账号展示别名，留空默认取邮箱前缀
	Email           string `json:"email"`                     // Google 邮箱，用于与 Flow 视频积分合并到同一账号
	Tier            string `json:"tier,omitempty"`            // "ai_pro" | "ai_ultra" | "free"
	BillingResetDay int    `json:"billingResetDay,omitempty"` // 账单清零日（0 表示未指定）
	Enabled         bool   `json:"enabled"`                   // 是否参与定时与远程刷新
}

// WSLSettings 控制 Go 总端直接驱动本机 WSL2 内官方 agy CLI 采集 Antigravity 编程额度的行为。
//
// 典型配置样例：
//
//	{
//	  "enabled": true,
//	  "distro": "GeminiAgyWSL",
//	  "binaryPath": "/usr/local/bin/agy",
//	  "profilesRoot": "/var/lib/agy-profiles",
//	  "intervalMinutes": 60,
//	  "activeStartHour": 8,
//	  "activeEndHour": 22,
//	  "timeoutSeconds": 35,
//	  "profiles": [
//	    {"id": "leo", "email": "leobert.lan93@gmail.com", "label": "leobert.lan93", "tier": "ai_pro", "enabled": true}
//	  ]
//	}
type WSLSettings struct {
	Enabled         bool         `json:"enabled"`
	Distro          string       `json:"distro"`
	BinaryPath      string       `json:"binaryPath"`
	ProfilesRoot    string       `json:"profilesRoot"`
	IntervalMinutes int          `json:"intervalMinutes"` // 自动刷新间隔（分钟）；0 表示仅按需/QQ 触发
	ActiveStartHour int          `json:"activeStartHour"` // 自动刷新活跃开始小时 [0..23]
	ActiveEndHour   int          `json:"activeEndHour"`   // 自动刷新活跃结束小时 [1..24]
	TimeoutSeconds  int          `json:"timeoutSeconds"`  // 单账号 agy usage 超时（秒）
	Profiles        []WSLProfile `json:"profiles"`
}

// FlowSettings 控制本机 Go 总端按需瞬时托管正版 Chrome 独立目录（原生 CDP）采集 Google Flow 视频积分。
// 与 WSLSettings.Profiles 共用同一份账号列表（按 ID 映射到 <ProfilesDir>/<id>），彻底告别浏览器扩展与常驻窗口。
//
// 典型配置样例：
//
//	{
//	  "enabled": true,
//	  "chromePath": "",
//	  "profilesDir": "",
//	  "targetUrl": "https://labs.google/fx/tools/flow",
//	  "intervalHours": 6,
//	  "activeStartHour": 8,
//	  "activeEndHour": 22,
//	  "timeoutSeconds": 30
//	}
type FlowSettings struct {
	Enabled         bool   `json:"enabled"`
	ChromePath      string `json:"chromePath,omitempty"`  // 留空自动探测本机 Chrome / Edge
	ProfilesDir     string `json:"profilesDir,omitempty"` // 留空默认为 <dataDir>/flow-profiles
	TargetURL       string `json:"targetUrl,omitempty"`   // 默认 https://labs.google/fx/tools/flow
	IntervalHours   int    `json:"intervalHours"`         // 自动低频采集间隔（小时），0=仅按需触发
	ActiveStartHour int    `json:"activeStartHour"`       // 活跃开始小时 [0..23]
	ActiveEndHour   int    `json:"activeEndHour"`         // 活跃结束小时 [1..24]
	TimeoutSeconds  int    `json:"timeoutSeconds"`        // 单账号无头采集超时（秒）
}

type Settings struct {
	VeoLiteCost       int              `json:"veoLiteCost"`
	VeoQualityCost    int              `json:"veoQualityCost"`
	ExpiryWarningDays int              `json:"expiryWarningDays"`
	Notify            NotifySettings   `json:"notify"`
	Sentinel          SentinelSettings `json:"sentinel"`
	WSL               WSLSettings      `json:"wsl"`
	Flow              FlowSettings     `json:"flow"`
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
	Status                string           `json:"status,omitempty"`
	RemainingPct          *int             `json:"remainingPct,omitempty"`
	WeeklyRemainingPct    *int             `json:"weeklyRemainingPct,omitempty"`
	WindowHours           int              `json:"windowHours,omitempty"`
	ResetAt               string           `json:"resetAt,omitempty"`
	CooldownMinutes       *int             `json:"cooldownMinutes,omitempty"`
	WeeklyResetAt         string           `json:"weeklyResetAt,omitempty"`
	WeeklyCooldownMinutes *int             `json:"weeklyCooldownMinutes,omitempty"`
	Models                []ModelQuotaItem `json:"models,omitempty"`
	Source                string           `json:"source,omitempty"`
	// Fresh 为 nil 或 true 表示确认拿到最新数据；显式为 false 表示本次采集未确认最新，
	// 总端保留原有历史额度与 LastSyncedAt 不覆盖，仅记录 Stale 告警与 StaleReason。
	Fresh       *bool  `json:"fresh,omitempty"`
	FreshStatus string `json:"freshStatus,omitempty"`
	StaleReason string `json:"staleReason,omitempty"`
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
			QQBot:              QQBotConfig{TargetType: "c2c"},
			OneBot:             OneBotConfig{TargetType: "private"},
			NotifyOnReset:      false,
			NotifyOnExpiring:   true,
			NotifyOnRemoteDone: false,
		},
		Sentinel: SentinelSettings{
			Enabled:         false,
			IntervalMinutes: 30,
			FeedURLs:        []string{},
		},
		WSL: WSLSettings{
			Enabled:         false,
			Distro:          "GeminiAgyWSL",
			BinaryPath:      "/usr/local/bin/agy",
			ProfilesRoot:    "/var/lib/agy-profiles",
			IntervalMinutes: 60,
			ActiveStartHour: 8,
			ActiveEndHour:   22,
			TimeoutSeconds:  35,
			Profiles:        []WSLProfile{},
		},
		Flow: FlowSettings{
			Enabled:         false,
			TargetURL:       "https://labs.google/fx/tools/flow",
			IntervalHours:   6,
			ActiveStartHour: 8,
			ActiveEndHour:   22,
			TimeoutSeconds:  30,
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
