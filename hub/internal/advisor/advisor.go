// Package advisor implements pure mathematical quota evaluation and scheduling
// for multi-account Google AI One assets (Antigravity coding quotas + Veo video credits).
//
// 数学模型说明（双窗单位时间密度耦合模型）：
//
//  1. 编程额度双维度与推荐权重 W(a)：
//     每个账号拥有两个耦合的「过期即作废」额度桶：周池（战略总资产，周期 W_w = 168h）
//     与 5H 短窗（战术限流阀，周期 W_5h = windowHours，Pro/Ultra 默认 5h）。
//     对任一维度 k ∈ {week, 5h}：
//       - 有效剩余时间：t_{k,eff} = max(t_k, t_{k,min})，未开窗/无倒计时按满窗 t_k = W_k 计；
//         其中时间底界 t_{5h,min} = 0.5h、t_{w,min} = 6h，避免临重置前几分钟产生 1/t -> ∞ 奇点，
//         同时过滤极小残余碎片对切换决策的误导。
//       - 单位剩余时间额度（必需消耗速率）：r_k = q_k / t_{k,eff}（5H 以 %/h 表示，周池以 %/天 表示）。
//       - 无量纲相对密度（相对全窗均匀消耗的倍率）：
//           ρ_k = r_k / (100% / W_k) = (q_k / 100) / (t_{k,eff} / W_k)
//         满额未开窗账号严格满足 ρ_w = ρ_5h = 1.0。
//     双维度耦合规则：
//       - 5H 维度作为短时水龙头存在消费速率上限（收益递减），通过单调有界饱和映射：
//           f_5h(ρ) = 2ρ / (ρ + 1) ∈ [0, 2)
//         保留零点 f(0)=0 与基准不动点 f(1)=1：当 ρ_5h < 1（短窗紧张）时显著降权；
//         当 ρ_5h 远大于 1（已超人工消费上限）时平滑饱和，避免「短窗临重置但周池宽裕」反超「周池临期」账号。
//       - 采用加权几何乘积（乘性耦合）兼顾短板约束与双维权重：
//           W(a) = γ_tier · ρ_w^0.65 · f_5h(ρ_5h)^0.35
//         其中套餐容量系数 γ_tier（Free=0.75, Pro=1.00, Ultra=1.20）体现同比例下高套餐绝对配额更大；
//         满额未开窗 AI Pro 账号的基准权重恰好为 W = 1.00。
//       - 所有已知且未冷却账号（ready 与 low）统一按 W(a) 连续排序，取消旧版按固定百分比硬切 status 档位造成的断层；
//         仅将冷却（5H=0 或周池=0）与未采集（unknown）分离到后置分组。
//       - Score ∈ [0, 100) 为 W(a) 的单调有界展示投影 100·W/(W+1)，保留向后兼容。
//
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

const (
	weeklyWindowHours     = 168.0 // 7 * 24h
	minEffectiveFiveHours = 0.5   // 30m: minimum practical coding sprint horizon to prevent t -> 0 singularity
	minEffectiveWeekHours = 6.0   // 6h: roughly one active workday / short-window cycle floor for weekly pool
	weeklyExponent        = 0.65  // strategic scarcity weight (weekly pool is the hard total capacity)
	fiveHourExponent      = 0.35  // tactical availability & active-window harvesting weight
	unknownDimNeutralRho  = 0.70  // conservative neutral density when only one of the two dimensions was captured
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
	Stale               bool                   `json:"stale"`
	StaleReason         string                 `json:"staleReason,omitempty"`
	LastSyncedAt        string                 `json:"lastSyncedAt,omitempty"`
	LastAttemptAt       string                 `json:"lastAttemptAt,omitempty"`
	LastFreshStatus     string                 `json:"lastFreshStatus,omitempty"`
	FiveHourRate        float64                `json:"fiveHourRate"`     // %/h remaining in effective 5h horizon (0 if unknown)
	WeeklyRatePerDay    float64                `json:"weeklyRatePerDay"` // %/day remaining in effective weekly horizon (0 if unknown)
	FiveHourDensity     float64                `json:"fiveHourDensity"`  // normalized pace ratio vs uniform 5h burn (1.0 = full untouched)
	WeeklyDensity       float64                `json:"weeklyDensity"`    // normalized pace ratio vs uniform weekly burn (1.0 = full untouched)
	PriorityWeight      float64                `json:"priorityWeight"`   // coupled dual-window scheduling weight (1.0 = untouched AI Pro)
	Score               float64                `json:"score"`            // monotonic [0, 100) projection of PriorityWeight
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
	CodingStaleCount          int `json:"codingStaleCount"`
	TotalVideoRemaining       int `json:"totalVideoRemaining"`
	TotalVideoMonthly         int `json:"totalVideoMonthly"`
	ExpiringVideoCreditsTotal int `json:"expiringVideoCreditsTotal"`
}

type CodingPlan struct {
	Recommended      *EvaluatedAccount  `json:"recommended,omitempty"`
	NextRecovery     *EvaluatedAccount  `json:"nextRecovery,omitempty"`
	HasStaleAccounts bool               `json:"hasStaleAccounts"`
	Ranking          []EvaluatedAccount `json:"ranking"`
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
			} else if weekPct >= 0 && weekPct < 100 {
				// Weekly reset timestamp has elapsed; treat the weekly pool as freshly refilled.
				weekPct = 100
				autoRecovered = true
			}
		}
	}

	if codingKnown && acc.Coding.ResetAt != "" {
		if resetTime, err := time.Parse(time.RFC3339, acc.Coding.ResetAt); err == nil {
			if resetTime.After(now) {
				cooldownMs = resetTime.Sub(now).Milliseconds()
			} else if remPct >= 0 && remPct < 100 && weekPct != 0 {
				// 5h reset timestamp has elapsed; treat the short window as freshly refilled.
				remPct = 100
				autoRecovered = true
			}
		}
	}

	if codingKnown {
		if weekPct == 0 || remPct == 0 {
			status = "cooldown"
		} else if (remPct >= 0 && remPct <= 30) || (weekPct >= 0 && weekPct <= 20) {
			status = "low"
		} else {
			status = "ready"
		}
	}

	fiveHourRate := 0.0
	weeklyRatePerDay := 0.0
	fiveHourDensity := 0.0
	weeklyDensity := 0.0
	priorityWeight := 0.0
	score := 0.0
	if codingKnown && status != "cooldown" {
		windowHFloat := float64(windowH)
		if windowHFloat <= 0 {
			windowHFloat = 5.0
		}

		// 1. Weekly strategic burn density (quota per unit remaining time vs uniform 100%/168h).
		effRhoW := unknownDimNeutralRho
		if weekPct >= 0 {
			remWeekH := weeklyWindowHours
			if weeklyCooldownMs > 0 {
				remWeekH = math.Min(weeklyWindowHours, float64(weeklyCooldownMs)/3600000.0)
			}
			effWeekH := math.Max(remWeekH, minEffectiveWeekHours)
			rateWeekPerH := float64(weekPct) / effWeekH
			weeklyRatePerDay = round1(rateWeekPerH * 24.0)
			weeklyDensity = round2((float64(weekPct) / 100.0) / (effWeekH / weeklyWindowHours))
			effRhoW = (float64(weekPct) / 100.0) / (effWeekH / weeklyWindowHours)
		}

		// 2. 5H short-window tactical density (quota per unit remaining time vs uniform 100%/windowHours).
		effRho5h := unknownDimNeutralRho
		if remPct >= 0 {
			rem5hH := windowHFloat
			if cooldownMs > 0 {
				rem5hH = math.Min(windowHFloat, float64(cooldownMs)/3600000.0)
			}
			eff5hH := math.Max(rem5hH, minEffectiveFiveHours)
			fiveHourRate = round1(float64(remPct) / eff5hH)
			fiveHourDensity = round2((float64(remPct) / 100.0) / (eff5hH / windowHFloat))
			effRho5h = (float64(remPct) / 100.0) / (eff5hH / windowHFloat)
		}

		// 3. Smooth concave saturation for 5h tap: f(0)=0, f(1)=1, lim_{ρ->∞} f(ρ)=2.
		// Prevents an expiring short window on a weekly-abundant account from overriding
		// an account whose weekly budget is about to expire unused.
		sat5h := (2.0 * effRho5h) / (effRho5h + 1.0)

		tierMul := 1.0
		switch preset.ID {
		case "ai_ultra":
			tierMul = 1.20
		case "free":
			tierMul = 0.75
		}

		rawWeight := tierMul * math.Pow(effRhoW, weeklyExponent) * math.Pow(sat5h, fiveHourExponent)
		priorityWeight = round2(rawWeight)
		score = round1(100.0 * rawWeight / (rawWeight + 1.0))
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
			Stale:               acc.Coding.Stale,
			StaleReason:         acc.Coding.StaleReason,
			LastSyncedAt:        acc.Coding.LastSyncedAt,
			LastAttemptAt:       acc.Coding.LastAttemptAt,
			LastFreshStatus:     acc.Coding.LastFreshStatus,
			FiveHourRate:        fiveHourRate,
			WeeklyRatePerDay:    weeklyRatePerDay,
			FiveHourDensity:     fiveHourDensity,
			WeeklyDensity:       weeklyDensity,
			PriorityWeight:      priorityWeight,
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

	// Coding ranking:
	// Partition strictly by true availability (available > cooldown > unknown) so low-percentage
	// accounts whose reset is imminent compete fairly on PriorityWeight instead of hitting a cliff.
	availGroup := func(c EvaluatedCoding) int {
		if !c.Known || c.Status == "unknown" {
			return 1
		}
		if c.Status == "cooldown" {
			return 2
		}
		return 3
	}
	codingRanking := append([]EvaluatedAccount(nil), evaluated...)
	sort.SliceStable(codingRanking, func(i, j int) bool {
		a, b := codingRanking[i], codingRanking[j]
		ga, gb := availGroup(a.Coding), availGroup(b.Coding)
		if ga != gb {
			return ga > gb
		}
		if ga == 2 {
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
		if a.Coding.PriorityWeight != b.Coding.PriorityWeight {
			return a.Coding.PriorityWeight > b.Coding.PriorityWeight
		}
		if a.Coding.WeeklyDensity != b.Coding.WeeklyDensity {
			return a.Coding.WeeklyDensity > b.Coding.WeeklyDensity
		}
		if a.Coding.FiveHourDensity != b.Coding.FiveHourDensity {
			return a.Coding.FiveHourDensity > b.Coding.FiveHourDensity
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
		if ev.Coding.Stale {
			summary.CodingStaleCount++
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
			parts := make([]string, 0, 4)
			parts = append(parts, bestCoding.Preset.ShortName)
			if bestCoding.Coding.RemainingPct >= 0 {
				parts = append(parts, fmt.Sprintf("5H %d%%", bestCoding.Coding.RemainingPct))
			}
			if bestCoding.Coding.WeeklyRemainingPct >= 0 {
				if bestCoding.Coding.WeeklyRatePerDay > 0 {
					parts = append(parts, fmt.Sprintf("周池 %d%% (%.0f%%/天)", bestCoding.Coding.WeeklyRemainingPct, bestCoding.Coding.WeeklyRatePerDay))
				} else {
					parts = append(parts, fmt.Sprintf("周池 %d%%", bestCoding.Coding.WeeklyRemainingPct))
				}
			}
			if bestCoding.Coding.PriorityWeight > 0 {
				parts = append(parts, fmt.Sprintf("权重 %.2f×", bestCoding.Coding.PriorityWeight))
			}
			if bestCoding.Coding.Stale {
				parts = append(parts, "含历史缓存")
			}
			detail := joinDot(parts)
			if nextRecovery != nil {
				recText := FormatDuration(effectiveRecoveryMs(nextRecovery.Coding))
				if recText != "" {
					detail += fmt.Sprintf("；「%s」预计 %s 后恢复", nextRecovery.Account.Label, recText)
				}
			}
			level := "success"
			if bestCoding.Coding.Status == "low" || bestCoding.Coding.Stale {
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
			Recommended:      bestCoding,
			NextRecovery:     nextRecovery,
			HasStaleAccounts: summary.CodingStaleCount > 0,
			Ranking:          codingRanking,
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

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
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
