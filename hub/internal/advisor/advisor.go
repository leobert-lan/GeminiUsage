// Package advisor implements pure mathematical quota evaluation and scheduling
// for multi-account Google AI One assets (Antigravity coding quotas + Veo video credits).
//
// 数学模型说明：
//  1. 编程额度评分 S_coding(a) ∈ [0, 100]：
//     仅对已知且非冷却账号计算综合分：
//       S = 0.50 * r_5h + 0.35 * r_week + tierScore + idleBonus
//     其中 r_5h 为 5 小时短窗剩余百分比，r_week 为周池剩余百分比（未采集时按保守值 50 计，避免虚高），
//     tierScore (Free=0, Pro=6, Ultra=10)，idleBonus ∈ [0, 5] 随闲置时长递增。
//     若周池余量为 0%，即使短窗未清零也判定为冷却不可用；未采集账号（status="unknown"）绝不参与推荐。
//  2. 视频 / AI 积分紧迫度 U_video(a)：
//     仅对已采集（Remaining >= 0）的账号计算日耗与临期预警，绝不基于默认假值误报。
package advisor

import (
	"fmt"
	"math"
	"sort"
	"time"

	"gemini-usage-hub/internal/model"
)

type EvaluatedCoding struct {
	Known               bool                   `json:"known"`
	Status              string                 `json:"status"` // "unknown" | "ready" | "low" | "cooldown"
	RemainingPct        int                    `json:"remainingPct"`
	WeeklyRemainingPct  int                    `json:"weeklyRemainingPct"`
	WindowHours         int                    `json:"windowHours"`
	CooldownRemainingMs int64                  `json:"cooldownRemainingMs"`
	CooldownText        string                 `json:"cooldownText"`
	WeeklyCooldownMs    int64                  `json:"weeklyCooldownMs"`
	WeeklyCooldownText  string                 `json:"weeklyCooldownText"`
	AutoRecovered       bool                   `json:"autoRecovered"`
	Score               float64                `json:"score"`
	Models              []model.ModelQuotaItem `json:"models,omitempty"`
}

type EvaluatedVideo struct {
	Known             bool   `json:"known"`
	Remaining         int    `json:"remaining"`
	MonthlyTotal      int    `json:"monthlyTotal"`
	RemainingPct      int    `json:"remainingPct"`
	NextResetDate     string `json:"nextResetDate"`
	DaysLeft          int    `json:"daysLeft"`
	DailyBurnNeeded   int    `json:"dailyBurnNeeded"`
	ExpiringSoon      bool   `json:"expiringSoon"`
	EstVeoLiteRuns    int    `json:"estVeoLiteRuns"`
	EstVeoQualityRuns int    `json:"estVeoQualityRuns"`
}

type EvaluatedAccount struct {
	Account model.Account    `json:"account"`
	Preset  model.TierPreset `json:"preset"`
	Coding  EvaluatedCoding  `json:"coding"`
	Video   EvaluatedVideo   `json:"video"`
}

type Summary struct {
	TotalAccounts             int `json:"totalAccounts"`
	CodingReadyCount          int `json:"codingReadyCount"`
	CodingLowCount            int `json:"codingLowCount"`
	CodingCooldownCount       int `json:"codingCooldownCount"`
	CodingUnknownCount        int `json:"codingUnknownCount"`
	TotalVideoRemaining       int `json:"totalVideoRemaining"`
	TotalVideoMonthly         int `json:"totalVideoMonthly"`
	ExpiringVideoCreditsTotal int `json:"expiringVideoCreditsTotal"`
}

type CodingPlan struct {
	Recommended  *EvaluatedAccount  `json:"recommended,omitempty"`
	NextRecovery *EvaluatedAccount  `json:"nextRecovery,omitempty"`
	Ranking      []EvaluatedAccount `json:"ranking"`
}

type VideoPlan struct {
	Recommended    *EvaluatedAccount  `json:"recommended,omitempty"`
	ExpiringAlerts []EvaluatedAccount `json:"expiringAlerts"`
	Ranking        []EvaluatedAccount `json:"ranking"`
}

type Suggestion struct {
	Level    string `json:"level"`    // "success" | "warning" | "danger" | "info"
	Category string `json:"category"` // "coding" | "video" | "sentinel" | "onboarding"
	Title    string `json:"title"`
	Detail   string `json:"detail"`
}

type Plan struct {
	Evaluated   []EvaluatedAccount `json:"evaluated"`
	Summary     Summary            `json:"summary"`
	CodingPlan  CodingPlan         `json:"codingPlan"`
	VideoPlan   VideoPlan          `json:"videoPlan"`
	Suggestions []Suggestion       `json:"suggestions"`
}

// ResolveNextVideoResetDate computes the next monthly reset date, safely clamping
// billingResetDay=31 in shorter months like February.
func ResolveNextVideoResetDate(acc model.Account, now time.Time) time.Time {
	loc := now.Location()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)

	if acc.Video.ResetDate != "" {
		if parsed, err := time.ParseInLocation("2006-01-02", acc.Video.ResetDate, loc); err == nil {
			if !parsed.Before(todayStart) {
				return parsed
			}
		}
	}

	day := acc.BillingResetDay
	if day < 1 {
		day = 1
	} else if day > 31 {
		day = 31
	}

	daysThisMonth := daysInMonth(now.Year(), now.Month())
	candThis := time.Date(now.Year(), now.Month(), minInt(day, daysThisMonth), 0, 0, 0, 0, loc)
	if candThis.After(todayStart) {
		return candThis
	}

	nextMonthFirst := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, loc)
	daysNextMonth := daysInMonth(nextMonthFirst.Year(), nextMonthFirst.Month())
	return time.Date(nextMonthFirst.Year(), nextMonthFirst.Month(), minInt(day, daysNextMonth), 0, 0, 0, 0, loc)
}

func EvaluateAccount(acc model.Account, now time.Time, settings model.Settings) EvaluatedAccount {
	preset := model.GetTierPreset(acc.Tier)

	// 1. Coding evaluation
	remPct := acc.Coding.RemainingPct
	if remPct < -1 || remPct > 100 {
		remPct = -1
	}
	weekPct := acc.Coding.WeeklyRemainingPct
	if weekPct < -1 || weekPct > 100 {
		weekPct = -1
	}
	windowH := acc.Coding.WindowHours
	if windowH <= 0 {
		windowH = preset.DefaultCodingWindowHours
	}

	status := acc.Coding.Status
	codingKnown := !(status == "unknown" || (remPct < 0 && weekPct < 0))
	if !codingKnown {
		status = "unknown"
		remPct = -1
		weekPct = -1
	} else if status != "ready" && status != "low" && status != "cooldown" {
		status = "ready"
	}

	var cooldownMs int64
	var weeklyCooldownMs int64
	autoRecovered := false

	if codingKnown && acc.Coding.WeeklyResetAt != "" {
		if wReset, err := time.Parse(time.RFC3339, acc.Coding.WeeklyResetAt); err == nil {
			if wReset.After(now) {
				weeklyCooldownMs = wReset.Sub(now).Milliseconds()
			} else if weekPct == 0 {
				weekPct = 100
				autoRecovered = true
			}
		}
	}

	if codingKnown && acc.Coding.ResetAt != "" {
		if resetTime, err := time.Parse(time.RFC3339, acc.Coding.ResetAt); err == nil {
			if resetTime.After(now) {
				cooldownMs = resetTime.Sub(now).Milliseconds()
			} else if (status == "cooldown" || status == "low") && weekPct != 0 {
				status = "ready"
				remPct = 100
				autoRecovered = true
			}
		}
	}

	if codingKnown {
		if weekPct == 0 || remPct == 0 {
			status = "cooldown"
		} else if status == "ready" && ((remPct >= 0 && remPct <= 30) || (weekPct >= 0 && weekPct <= 20)) {
			status = "low"
		}
	}

	score := 0.0
	if codingKnown && status != "cooldown" {
		effWeek := 50.0
		if weekPct >= 0 {
			effWeek = float64(weekPct)
		}
		eff5h := effWeek
		if remPct >= 0 {
			eff5h = float64(remPct)
		}
		idleBonus := 5.0
		if acc.Coding.LastUsedAt != "" {
			if usedTime, err := time.Parse(time.RFC3339, acc.Coding.LastUsedAt); err == nil {
				hoursSince := now.Sub(usedTime).Hours()
				if hoursSince < 0 {
					hoursSince = 0
				}
				idleBonus = math.Min(5.0, hoursSince/2.0)
			}
		}
		tierScore := 0.0
		switch preset.ID {
		case "ai_ultra":
			tierScore = 10.0
		case "ai_pro":
			tierScore = 6.0
		}
		score = 0.50*eff5h + 0.35*effWeek + tierScore + idleBonus
		score = math.Min(100.0, math.Round(score*10)/10)
	}

	// 2. Video / AI credits evaluation
	videoKnown := acc.Video.Remaining >= 0
	videoRem := -1
	videoTotal := maxInt(0, acc.Video.MonthlyTotal)
	videoPct := 0
	nextResetStr := ""
	daysLeft := 0
	dailyBurn := 0
	expiringSoon := false
	estLite := 0
	estQual := 0

	if videoKnown {
		videoRem = acc.Video.Remaining
		if videoTotal > 0 {
			videoPct = minInt(100, int(math.Round(float64(videoRem)*100.0/float64(videoTotal))))
		}

		hasResetAnchor := acc.Video.ResetDate != "" || acc.BillingResetDay >= 1
		if hasResetAnchor {
			nextReset := ResolveNextVideoResetDate(acc, now)
			todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
			daysLeft = int(math.Ceil(nextReset.Sub(todayStart).Hours() / 24.0))
			if daysLeft < 1 {
				daysLeft = 1
			}
			nextResetStr = nextReset.Format("2006-01-02")
			if videoRem > 0 {
				dailyBurn = int(math.Ceil(float64(videoRem) / float64(daysLeft)))
			}
			warnDays := settings.ExpiryWarningDays
			if warnDays <= 0 {
				warnDays = 7
			}
			expiringSoon = videoRem > 0 && daysLeft <= warnDays
		}

		liteCost := settings.VeoLiteCost
		if liteCost <= 0 {
			liteCost = 10
		}
		qualCost := settings.VeoQualityCost
		if qualCost <= 0 {
			qualCost = 50
		}
		estLite = videoRem / liteCost
		estQual = videoRem / qualCost
	}

	return EvaluatedAccount{
		Account: acc,
		Preset:  preset,
		Coding: EvaluatedCoding{
			Known:               codingKnown,
			Status:              status,
			RemainingPct:        remPct,
			WeeklyRemainingPct:  weekPct,
			WindowHours:         windowH,
			CooldownRemainingMs: cooldownMs,
			CooldownText:        FormatDuration(cooldownMs),
			WeeklyCooldownMs:    weeklyCooldownMs,
			WeeklyCooldownText:  FormatDuration(weeklyCooldownMs),
			AutoRecovered:       autoRecovered,
			Score:               score,
			Models:              acc.Coding.Models,
		},
		Video: EvaluatedVideo{
			Known:             videoKnown,
			Remaining:         videoRem,
			MonthlyTotal:      videoTotal,
			RemainingPct:      videoPct,
			NextResetDate:     nextResetStr,
			DaysLeft:          daysLeft,
			DailyBurnNeeded:   dailyBurn,
			ExpiringSoon:      expiringSoon,
			EstVeoLiteRuns:    estLite,
			EstVeoQualityRuns: estQual,
		},
	}
}

func BuildPlan(accounts []model.Account, now time.Time, settings model.Settings, holidayAlert string) Plan {
	evaluated := make([]EvaluatedAccount, 0, len(accounts))
	for _, acc := range accounts {
		evaluated = append(evaluated, EvaluateAccount(acc, now, settings))
	}

	// Coding ranking
	statusRank := map[string]int{"ready": 4, "low": 3, "cooldown": 2, "unknown": 1}
	codingRanking := append([]EvaluatedAccount(nil), evaluated...)
	sort.SliceStable(codingRanking, func(i, j int) bool {
		a, b := codingRanking[i], codingRanking[j]
		if statusRank[a.Coding.Status] != statusRank[b.Coding.Status] {
			return statusRank[a.Coding.Status] > statusRank[b.Coding.Status]
		}
		if a.Coding.Status == "cooldown" {
			ai := effectiveRecoveryMs(a.Coding)
			bi := effectiveRecoveryMs(b.Coding)
			if ai <= 0 {
				ai = math.MaxInt64
			}
			if bi <= 0 {
				bi = math.MaxInt64
			}
			return ai < bi
		}
		if a.Coding.Score != b.Coding.Score {
			return a.Coding.Score > b.Coding.Score
		}
		return a.Account.Label < b.Account.Label
	})

	var bestCoding *EvaluatedAccount
	for i := range codingRanking {
		if codingRanking[i].Coding.Known && codingRanking[i].Coding.Status != "cooldown" {
			c := codingRanking[i]
			bestCoding = &c
			break
		}
	}

	var nextRecovery *EvaluatedAccount
	for i := range codingRanking {
		ms := effectiveRecoveryMs(codingRanking[i].Coding)
		if codingRanking[i].Coding.Status == "cooldown" && ms > 0 {
			if nextRecovery == nil || ms < effectiveRecoveryMs(nextRecovery.Coding) {
				c := codingRanking[i]
				nextRecovery = &c
			}
		}
	}

	// Video ranking
	videoRanking := make([]EvaluatedAccount, 0, len(evaluated))
	for _, ev := range evaluated {
		if ev.Video.Known && ev.Video.Remaining > 0 {
			videoRanking = append(videoRanking, ev)
		}
	}
	sort.SliceStable(videoRanking, func(i, j int) bool {
		a, b := videoRanking[i], videoRanking[j]
		if a.Video.ExpiringSoon != b.Video.ExpiringSoon {
			return a.Video.ExpiringSoon
		}
		if a.Video.DailyBurnNeeded != b.Video.DailyBurnNeeded {
			return a.Video.DailyBurnNeeded > b.Video.DailyBurnNeeded
		}
		if a.Video.DaysLeft != b.Video.DaysLeft && a.Video.DaysLeft > 0 && b.Video.DaysLeft > 0 {
			return a.Video.DaysLeft < b.Video.DaysLeft
		}
		return a.Video.Remaining > b.Video.Remaining
	})

	var bestVideo *EvaluatedAccount
	if len(videoRanking) > 0 {
		v := videoRanking[0]
		bestVideo = &v
	}

	expiringAlerts := make([]EvaluatedAccount, 0)
	for _, v := range videoRanking {
		if v.Video.ExpiringSoon {
			expiringAlerts = append(expiringAlerts, v)
		}
	}

	summary := Summary{TotalAccounts: len(evaluated)}
	for _, ev := range evaluated {
		switch ev.Coding.Status {
		case "ready":
			summary.CodingReadyCount++
		case "low":
			summary.CodingLowCount++
		case "cooldown":
			summary.CodingCooldownCount++
		default:
			summary.CodingUnknownCount++
		}
		if ev.Video.Known {
			summary.TotalVideoRemaining += ev.Video.Remaining
			summary.TotalVideoMonthly += ev.Video.MonthlyTotal
			if ev.Video.ExpiringSoon {
				summary.ExpiringVideoCreditsTotal += ev.Video.Remaining
			}
		}
	}

	suggestions := make([]Suggestion, 0, 4)
	if holidayAlert != "" {
		suggestions = append(suggestions, Suggestion{
			Level:    "info",
			Category: "sentinel",
			Title:    "临近高概率全员重置节点",
			Detail:   holidayAlert,
		})
	}

	if len(evaluated) == 0 {
		suggestions = append(suggestions, Suggestion{
			Level:    "info",
			Category: "onboarding",
			Title:    "尚无账号快照",
			Detail:   "在常开电脑的 Chrome Profile 中填好本服务 Tailscale 地址并上报，或点击下方手动添加账号。",
		})
	} else {
		if bestCoding != nil {
			parts := make([]string, 0, 3)
			parts = append(parts, bestCoding.Preset.ShortName)
			if bestCoding.Coding.RemainingPct >= 0 {
				parts = append(parts, fmt.Sprintf("5H %d%%", bestCoding.Coding.RemainingPct))
			}
			if bestCoding.Coding.WeeklyRemainingPct >= 0 {
				parts = append(parts, fmt.Sprintf("周池 %d%%", bestCoding.Coding.WeeklyRemainingPct))
			}
			detail := joinDot(parts)
			if nextRecovery != nil {
				recText := FormatDuration(effectiveRecoveryMs(nextRecovery.Coding))
				if recText != "" {
					detail += fmt.Sprintf("；「%s」预计 %s 后恢复", nextRecovery.Account.Label, recText)
				}
			}
			level := "success"
			if bestCoding.Coding.Status == "low" {
				level = "warning"
			}
			suggestions = append(suggestions, Suggestion{
				Level:    level,
				Category: "coding",
				Title:    fmt.Sprintf("编程优先用：%s", bestCoding.Account.Label),
				Detail:   detail,
			})
		} else if nextRecovery != nil {
			recText := FormatDuration(effectiveRecoveryMs(nextRecovery.Coding))
			suggestions = append(suggestions, Suggestion{
				Level:    "danger",
				Category: "coding",
				Title:    "所有已采集账号均在冷却中",
				Detail:   fmt.Sprintf("最快恢复：「%s」，还需 %s。", nextRecovery.Account.Label, recText),
			})
		}

		if len(expiringAlerts) > 0 {
			top := expiringAlerts[0]
			suggestions = append(suggestions, Suggestion{
				Level:    "warning",
				Category: "video",
				Title:    fmt.Sprintf("AI 积分临期：「%s」剩 %d", top.Account.Label, top.Video.Remaining),
				Detail:   fmt.Sprintf("距清零 %d 天（%s），建议日耗 %d。", top.Video.DaysLeft, top.Video.NextResetDate, top.Video.DailyBurnNeeded),
			})
		} else if bestVideo != nil {
			bal := fmt.Sprintf("剩 %d 积分", bestVideo.Video.Remaining)
			if bestVideo.Video.MonthlyTotal > 0 {
				bal = fmt.Sprintf("剩 %d / %d 积分", bestVideo.Video.Remaining, bestVideo.Video.MonthlyTotal)
			}
			if bestVideo.Video.DaysLeft > 0 {
				bal += fmt.Sprintf("，%d 天后清零", bestVideo.Video.DaysLeft)
			}
			suggestions = append(suggestions, Suggestion{
				Level:    "info",
				Category: "video",
				Title:    fmt.Sprintf("积分优先消耗：%s", bestVideo.Account.Label),
				Detail:   bal,
			})
		}
	}

	return Plan{
		Evaluated: evaluated,
		Summary:   summary,
		CodingPlan: CodingPlan{
			Recommended:  bestCoding,
			NextRecovery: nextRecovery,
			Ranking:      codingRanking,
		},
		VideoPlan: VideoPlan{
			Recommended:    bestVideo,
			ExpiringAlerts: expiringAlerts,
			Ranking:        videoRanking,
		},
		Suggestions: suggestions,
	}
}

func effectiveRecoveryMs(c EvaluatedCoding) int64 {
	if c.WeeklyRemainingPct == 0 && c.WeeklyCooldownMs > 0 {
		return c.WeeklyCooldownMs
	}
	if c.CooldownRemainingMs > 0 {
		return c.CooldownRemainingMs
	}
	return c.WeeklyCooldownMs
}

func FormatDuration(ms int64) string {
	if ms <= 0 {
		return ""
	}
	totalMin := int(math.Ceil(float64(ms) / 60000.0))
	d := totalMin / 1440
	h := (totalMin % 1440) / 60
	m := totalMin % 60
	if d > 0 {
		if h == 0 {
			return fmt.Sprintf("%d天", d)
		}
		return fmt.Sprintf("%d天 %d小时", d, h)
	}
	if h <= 0 {
		return fmt.Sprintf("%d分", m)
	}
	if m == 0 {
		return fmt.Sprintf("%d小时", h)
	}
	return fmt.Sprintf("%d小时 %d分", h, m)
}

func joinDot(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += " · "
		}
		out += p
	}
	return out
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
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
