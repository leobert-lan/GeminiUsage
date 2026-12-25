// Package advisor implements pure mathematical quota evaluation and scheduling
// for multi-account Google AI One assets (Antigravity coding quotas + Veo video credits).
//
// 数学模型说明：
//  1. 编程额度评分 S_coding(a)：
//     仅对可用账号计算综合分：
//       S = 0.55 * r_5h + 0.30 * r_week + tierBonus + idleBonus
//     其中 r_5h 为 5 小时短窗剩余百分比，r_week 为周池剩余百分比（未采集时按 100 计），
//     idleBonus 在 0..5 分间随距离上次使用时长递增，以平衡多账号磨损。
//     若进入临近全员福利重置预警（holidayAlert != ""），系统额外标注“优先消耗残余周额度”。
//  2. 视频积分紧迫度 U_video(a)：
//     视频积分按月清零不滚存，紧迫度定义为每日需消耗速率：
//       U = ceil(remaining / max(daysLeft, 1))
//     临期账号（daysLeft <= expiryWarningDays）强制置顶提醒，防止月末清零浪费。
package advisor

import (
	"fmt"
	"math"
	"sort"
	"time"

	"gemini-usage-hub/internal/model"
)

type EvaluatedCoding struct {
	Status              string                 `json:"status"`
	RemainingPct        int                    `json:"remainingPct"`
	WeeklyRemainingPct  int                    `json:"weeklyRemainingPct"`
	WindowHours         int                    `json:"windowHours"`
	CooldownRemainingMs int64                  `json:"cooldownRemainingMs"`
	CooldownText        string                 `json:"cooldownText"`
	AutoRecovered       bool                   `json:"autoRecovered"`
	Score               float64                `json:"score"`
	Models              []model.ModelQuotaItem `json:"models,omitempty"`
}

type EvaluatedVideo struct {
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
	status := acc.Coding.Status
	if status != "ready" && status != "low" && status != "cooldown" {
		status = "ready"
	}
	remPct := clampInt(acc.Coding.RemainingPct, 0, 100)
	weekPct := acc.Coding.WeeklyRemainingPct
	if weekPct < -1 || weekPct > 100 {
		weekPct = -1
	}
	windowH := acc.Coding.WindowHours
	if windowH <= 0 {
		windowH = preset.DefaultCodingWindowHours
	}

	var cooldownMs int64
	autoRecovered := false
	if acc.Coding.ResetAt != "" {
		if resetTime, err := time.Parse(time.RFC3339, acc.Coding.ResetAt); err == nil {
			if resetTime.After(now) {
				cooldownMs = resetTime.Sub(now).Milliseconds()
			} else if status == "cooldown" || status == "low" {
				status = "ready"
				remPct = 100
				autoRecovered = true
			}
		}
	}

	effectiveWeek := 100.0
	if weekPct >= 0 {
		effectiveWeek = float64(weekPct)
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

	score := 0.0
	if status != "cooldown" {
		score = 0.55*float64(remPct) + 0.30*effectiveWeek + preset.CodingTierBonus + idleBonus
		score = math.Round(score*10) / 10
	}

	// 2. Video credits evaluation
	nextReset := ResolveNextVideoResetDate(acc, now)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	daysLeft := int(math.Ceil(nextReset.Sub(todayStart).Hours() / 24.0))
	if daysLeft < 1 {
		daysLeft = 1
	}

	videoRem := maxInt(0, acc.Video.Remaining)
	videoTotal := maxInt(0, acc.Video.MonthlyTotal)
	videoPct := 0
	if videoTotal > 0 {
		videoPct = minInt(100, int(math.Round(float64(videoRem)*100.0/float64(videoTotal))))
	}
	dailyBurn := 0
	if videoRem > 0 {
		dailyBurn = int(math.Ceil(float64(videoRem) / float64(daysLeft)))
	}

	warnDays := settings.ExpiryWarningDays
	if warnDays <= 0 {
		warnDays = 7
	}
	expiringSoon := videoRem > 0 && daysLeft <= warnDays

	liteCost := settings.VeoLiteCost
	if liteCost <= 0 {
		liteCost = 10
	}
	qualCost := settings.VeoQualityCost
	if qualCost <= 0 {
		qualCost = 50
	}

	return EvaluatedAccount{
		Account: acc,
		Preset:  preset,
		Coding: EvaluatedCoding{
			Status:              status,
			RemainingPct:        remPct,
			WeeklyRemainingPct:  weekPct,
			WindowHours:         windowH,
			CooldownRemainingMs: cooldownMs,
			CooldownText:        FormatDuration(cooldownMs),
			AutoRecovered:       autoRecovered,
			Score:               score,
			Models:              acc.Coding.Models,
		},
		Video: EvaluatedVideo{
			Remaining:         videoRem,
			MonthlyTotal:      videoTotal,
			RemainingPct:      videoPct,
			NextResetDate:     nextReset.Format("2006-01-02"),
			DaysLeft:          daysLeft,
			DailyBurnNeeded:   dailyBurn,
			ExpiringSoon:      expiringSoon,
			EstVeoLiteRuns:    videoRem / liteCost,
			EstVeoQualityRuns: videoRem / qualCost,
		},
	}
}

func BuildPlan(accounts []model.Account, now time.Time, settings model.Settings, holidayAlert string) Plan {
	evaluated := make([]EvaluatedAccount, 0, len(accounts))
	for _, acc := range accounts {
		evaluated = append(evaluated, EvaluateAccount(acc, now, settings))
	}

	// Coding ranking
	statusRank := map[string]int{"ready": 3, "low": 2, "cooldown": 1}
	codingRanking := append([]EvaluatedAccount(nil), evaluated...)
	sort.SliceStable(codingRanking, func(i, j int) bool {
		a, b := codingRanking[i], codingRanking[j]
		if statusRank[a.Coding.Status] != statusRank[b.Coding.Status] {
			return statusRank[a.Coding.Status] > statusRank[b.Coding.Status]
		}
		if a.Coding.Status == "cooldown" {
			ai, bi := a.Coding.CooldownRemainingMs, b.Coding.CooldownRemainingMs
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
		if codingRanking[i].Coding.Status != "cooldown" {
			c := codingRanking[i]
			bestCoding = &c
			break
		}
	}

	var nextRecovery *EvaluatedAccount
	for i := range codingRanking {
		if codingRanking[i].Coding.Status == "cooldown" && codingRanking[i].Coding.CooldownRemainingMs > 0 {
			if nextRecovery == nil || codingRanking[i].Coding.CooldownRemainingMs < nextRecovery.Coding.CooldownRemainingMs {
				c := codingRanking[i]
				nextRecovery = &c
			}
		}
	}

	// Video ranking
	videoRanking := make([]EvaluatedAccount, 0, len(evaluated))
	for _, ev := range evaluated {
		if ev.Video.Remaining > 0 {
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
		return a.Video.DaysLeft < b.Video.DaysLeft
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
		}
		summary.TotalVideoRemaining += ev.Video.Remaining
		summary.TotalVideoMonthly += ev.Video.MonthlyTotal
		if ev.Video.ExpiringSoon {
			summary.ExpiringVideoCreditsTotal += ev.Video.Remaining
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
			weekText := ""
			if bestCoding.Coding.WeeklyRemainingPct >= 0 {
				weekText = fmt.Sprintf(" · 周余量 %d%%", bestCoding.Coding.WeeklyRemainingPct)
			}
			recoveryText := ""
			if nextRecovery != nil {
				recoveryText = fmt.Sprintf("；「%s」预计 %s 后回满", nextRecovery.Account.Label, nextRecovery.Coding.CooldownText)
			}
			level := "success"
			if bestCoding.Coding.Status == "low" {
				level = "warning"
			}
			suggestions = append(suggestions, Suggestion{
				Level:    level,
				Category: "coding",
				Title:    fmt.Sprintf("编程优先用：%s（综合分 %.1f）", bestCoding.Account.Label, bestCoding.Coding.Score),
				Detail:   fmt.Sprintf("%s · 短窗 %d%%%s%s", bestCoding.Preset.ShortName, bestCoding.Coding.RemainingPct, weekText, recoveryText),
			})
		} else if nextRecovery != nil {
			suggestions = append(suggestions, Suggestion{
				Level:    "danger",
				Category: "coding",
				Title:    "所有账号编程额度均在冷却中",
				Detail:   fmt.Sprintf("最快恢复：「%s」，还需 %s。", nextRecovery.Account.Label, nextRecovery.Coding.CooldownText),
			})
		}

		if len(expiringAlerts) > 0 {
			top := expiringAlerts[0]
			suggestions = append(suggestions, Suggestion{
				Level:    "warning",
				Category: "video",
				Title:    fmt.Sprintf("视频积分临期预警：「%s」剩 %d 积分", top.Account.Label, top.Video.Remaining),
				Detail:   fmt.Sprintf("距清零仅 %d 天（%s），建议日耗 %d 积分（约可生成 %d 条 Veo Lite 视频）。", top.Video.DaysLeft, top.Video.NextResetDate, top.Video.DailyBurnNeeded, top.Video.EstVeoLiteRuns),
			})
		} else if bestVideo != nil {
			suggestions = append(suggestions, Suggestion{
				Level:    "info",
				Category: "video",
				Title:    fmt.Sprintf("视频优先消耗：%s", bestVideo.Account.Label),
				Detail:   fmt.Sprintf("剩 %d / %d 积分，%d 天后清零（约 %d 条 Veo Lite）。", bestVideo.Video.Remaining, bestVideo.Video.MonthlyTotal, bestVideo.Video.DaysLeft, bestVideo.Video.EstVeoLiteRuns),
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

func FormatDuration(ms int64) string {
	if ms <= 0 {
		return "已恢复"
	}
	totalMin := int(math.Ceil(float64(ms) / 60000.0))
	h := totalMin / 60
	m := totalMin % 60
	if h <= 0 {
		return fmt.Sprintf("%d 分钟", m)
	}
	if m == 0 {
		return fmt.Sprintf("%d 小时", h)
	}
	return fmt.Sprintf("%d 小时 %d 分", h, m)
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
