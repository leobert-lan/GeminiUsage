package advisor

import (
	"testing"
	"time"

	"gemini-usage-hub/internal/model"
)

func TestBuildPlan_CodingScoreAndCooldownRecovery(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	settings := model.DefaultSettings()

	accounts := []model.Account{
		{
			ID: "a1", Label: "已回满冷却号", Tier: "ai_pro", BillingResetDay: 15,
			Coding: model.CodingQuota{
				Status: "cooldown", RemainingPct: 0, WeeklyRemainingPct: 90,
				ResetAt: now.Add(-10 * time.Minute).Format(time.RFC3339),
			},
			Video: model.VideoQuota{Remaining: 900, MonthlyTotal: 1000, ResetDate: "2026-12-27"},
		},
		{
			ID: "a2", Label: "周池偏低号", Tier: "ai_pro", BillingResetDay: 20,
			Coding: model.CodingQuota{
				Status: "ready", RemainingPct: 100, WeeklyRemainingPct: 20,
				LastUsedAt: now.Add(-1 * time.Hour).Format(time.RFC3339),
			},
			Video: model.VideoQuota{Remaining: 1000, MonthlyTotal: 1000, ResetDate: "2027-01-20"},
		},
		{
			ID: "a3", Label: "冷却中号", Tier: "ai_ultra", BillingResetDay: 5,
			Coding: model.CodingQuota{
				Status: "cooldown", RemainingPct: 0, WeeklyRemainingPct: 80,
				ResetAt: now.Add(90 * time.Minute).Format(time.RFC3339),
			},
			Video: model.VideoQuota{Remaining: 5000, MonthlyTotal: 25000, ResetDate: "2027-01-05"},
		},
	}

	plan := BuildPlan(accounts, now, settings, "")

	if plan.CodingPlan.Recommended == nil || plan.CodingPlan.Recommended.Account.ID != "a1" {
		t.Fatalf("expected a1 (auto-recovered + higher weekly pool) to be recommended, got %+v", plan.CodingPlan.Recommended)
	}
	if !plan.CodingPlan.Recommended.Coding.AutoRecovered {
		t.Fatalf("expected a1 AutoRecovered=true")
	}
	if plan.CodingPlan.NextRecovery == nil || plan.CodingPlan.NextRecovery.Account.ID != "a3" {
		t.Fatalf("expected a3 as next recovery, got %+v", plan.CodingPlan.NextRecovery)
	}
	if plan.VideoPlan.Recommended == nil || plan.VideoPlan.Recommended.Account.ID != "a1" {
		t.Fatalf("expected a1 (2 days left) as top video priority, got %+v", plan.VideoPlan.Recommended)
	}
	if len(plan.VideoPlan.ExpiringAlerts) != 1 {
		t.Fatalf("expected 1 expiring alert, got %d", len(plan.VideoPlan.ExpiringAlerts))
	}
}

func TestResolveNextVideoResetDate_ClampsFebruary31(t *testing.T) {
	now := time.Date(2027, 2, 10, 0, 0, 0, 0, time.UTC)
	acc := model.Account{BillingResetDay: 31}
	got := ResolveNextVideoResetDate(acc, now)
	if got.Format("2006-01-02") != "2027-02-28" {
		t.Fatalf("expected 2027-02-28, got %s", got.Format("2006-01-02"))
	}
}

func TestBuildPlan_UnknownNeverFabricatedAndWeeklyZeroForcesCooldown(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	settings := model.DefaultSettings()

	accounts := []model.Account{
		{
			ID: "u1", Label: "未采集号", Tier: "ai_pro",
			Coding: model.CodingQuota{Status: "unknown", RemainingPct: -1, WeeklyRemainingPct: -1},
			Video:  model.VideoQuota{Remaining: -1, MonthlyTotal: 0},
		},
		{
			ID: "w0", Label: "周池耗尽号", Tier: "ai_ultra",
			Coding: model.CodingQuota{
				Status: "ready", RemainingPct: 80, WeeklyRemainingPct: 0,
				WeeklyResetAt: now.Add(48 * time.Hour).Format(time.RFC3339),
			},
			Video: model.VideoQuota{Remaining: -1},
		},
		{
			ID: "ok1", Label: "健康号", Tier: "ai_ultra",
			Coding: model.CodingQuota{Status: "ready", RemainingPct: 100, WeeklyRemainingPct: 100},
			Video:  model.VideoQuota{Remaining: 500, MonthlyTotal: 1000},
		},
	}

	plan := BuildPlan(accounts, now, settings, "")
	if plan.Summary.CodingUnknownCount != 1 {
		t.Fatalf("expected 1 unknown coding account, got %d", plan.Summary.CodingUnknownCount)
	}
	if plan.Summary.CodingCooldownCount != 1 {
		t.Fatalf("expected weekly=0 account to be cooldown, got %d", plan.Summary.CodingCooldownCount)
	}
	if plan.CodingPlan.Recommended == nil || plan.CodingPlan.Recommended.Account.ID != "ok1" {
		t.Fatalf("expected ok1 recommended, got %+v", plan.CodingPlan.Recommended)
	}
	if plan.CodingPlan.Recommended.Coding.Score > 100.0 {
		t.Fatalf("expected score <= 100, got %.1f", plan.CodingPlan.Recommended.Coding.Score)
	}
	if plan.CodingPlan.NextRecovery == nil || plan.CodingPlan.NextRecovery.Account.ID != "w0" {
		t.Fatalf("expected w0 as next recovery, got %+v", plan.CodingPlan.NextRecovery)
	}
	if plan.CodingPlan.NextRecovery.Coding.WeeklyCooldownText != "2天" {
		t.Fatalf("expected 2天 weekly cooldown, got %q", plan.CodingPlan.NextRecovery.Coding.WeeklyCooldownText)
	}
	if len(plan.VideoPlan.ExpiringAlerts) != 0 {
		t.Fatalf("expected no fake expiring video alert without reset date, got %d", len(plan.VideoPlan.ExpiringAlerts))
	}
	if plan.Summary.TotalVideoRemaining != 500 {
		t.Fatalf("expected total video remaining 500 (excluding unknown -1), got %d", plan.Summary.TotalVideoRemaining)
	}
}

func TestBuildPlan_DualWindowRateDensityPrioritizesExpiringWeeklyAndHandlesEdgeCases(t *testing.T) {
	now := time.Date(2026, 12, 25, 6, 13, 0, 0, time.UTC)
	settings := model.DefaultSettings()

	// Real-world scenario mirroring live hub-state:
	// - bob:     5h 72% (45m left), week 93% (45h left)  -> highest weekly burn pressure (~49%/day) + rich 5h
	// - evan:    5h 18% (40m left), week 78% (68h left)  -> moderate-high weekly pressure (~28%/day) + 5h resets soon
	// - leobert: 5h 94% (36m left), week 99% (129h left) -> very comfortable weekly (5.4 days left), 5h saturated
	accounts := []model.Account{
		{
			ID: "leobert", Label: "leobert", Tier: "ai_pro",
			Coding: model.CodingQuota{
				Status:             "ready",
				RemainingPct:       94,
				WeeklyRemainingPct: 99,
				WindowHours:        5,
				ResetAt:            now.Add(36 * time.Minute).Format(time.RFC3339),
				WeeklyResetAt:      now.Add(129 * time.Hour).Format(time.RFC3339),
			},
		},
		{
			ID: "bob", Label: "bob", Tier: "ai_pro",
			Coding: model.CodingQuota{
				Status:             "ready",
				RemainingPct:       72,
				WeeklyRemainingPct: 93,
				WindowHours:        5,
				ResetAt:            now.Add(45 * time.Minute).Format(time.RFC3339),
				WeeklyResetAt:      now.Add(45 * time.Hour).Format(time.RFC3339),
			},
		},
		{
			ID: "evan", Label: "evan", Tier: "ai_pro",
			Coding: model.CodingQuota{
				Status:             "low",
				RemainingPct:       18,
				WeeklyRemainingPct: 78,
				WindowHours:        5,
				ResetAt:            now.Add(40 * time.Minute).Format(time.RFC3339),
				WeeklyResetAt:      now.Add(68 * time.Hour).Format(time.RFC3339),
			},
		},
	}

	plan := BuildPlan(accounts, now, settings, "")
	if plan.CodingPlan.Recommended == nil || plan.CodingPlan.Recommended.Account.ID != "bob" {
		t.Fatalf("expected bob (93%% weekly expiring in 45h) as #1, got %+v", plan.CodingPlan.Recommended)
	}
	if len(plan.CodingPlan.Ranking) != 3 ||
		plan.CodingPlan.Ranking[0].Account.ID != "bob" ||
		plan.CodingPlan.Ranking[1].Account.ID != "evan" ||
		plan.CodingPlan.Ranking[2].Account.ID != "leobert" {
		t.Fatalf("unexpected ranking order: %s, %s, %s",
			plan.CodingPlan.Ranking[0].Account.ID,
			plan.CodingPlan.Ranking[1].Account.ID,
			plan.CodingPlan.Ranking[2].Account.ID,
		)
	}
	if plan.CodingPlan.Ranking[0].Coding.WeeklyDensity <= 3.0 || plan.CodingPlan.Ranking[0].Coding.PriorityWeight <= 2.0 {
		t.Fatalf("expected strong weekly density and weight for bob, got %+v", plan.CodingPlan.Ranking[0].Coding)
	}
}

func TestBuildPlan_Guardrails_SaturationTimeFloorAndNoLowStatusCliff(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	settings := model.DefaultSettings()

	// 1. 5h saturation prevents an expiring 5h window on a weekly-abundant account
	//    from overriding an untouched-5h account whose weekly pool expires in 2 days.
	planSat := BuildPlan([]model.Account{
		{
			ID: "high5h_abundantW", Label: "A", Tier: "ai_pro",
			Coding: model.CodingQuota{
				Status: "ready", RemainingPct: 99, WeeklyRemainingPct: 99, WindowHours: 5,
				ResetAt:       now.Add(30 * time.Minute).Format(time.RFC3339),
				WeeklyResetAt: now.Add(144 * time.Hour).Format(time.RFC3339),
			},
		},
		{
			ID: "untouched5h_urgentW", Label: "B", Tier: "ai_pro",
			Coding: model.CodingQuota{
				Status: "ready", RemainingPct: 100, WeeklyRemainingPct: 90, WindowHours: 5,
				WeeklyResetAt: now.Add(48 * time.Hour).Format(time.RFC3339),
			},
		},
	}, now, settings, "")
	if planSat.CodingPlan.Recommended == nil || planSat.CodingPlan.Recommended.Account.ID != "untouched5h_urgentW" {
		t.Fatalf("expected untouched5h_urgentW to beat saturated-5h weekly-abundant account, got %+v", planSat.CodingPlan.Recommended)
	}

	// 2. Time floor prevents a tiny 5% sliver resetting in 2 minutes from beating a healthy 80%/2h window.
	planFloor := BuildPlan([]model.Account{
		{
			ID: "sliver", Label: "Sliver", Tier: "ai_pro",
			Coding: model.CodingQuota{
				Status: "low", RemainingPct: 5, WeeklyRemainingPct: 80, WindowHours: 5,
				ResetAt:       now.Add(2 * time.Minute).Format(time.RFC3339),
				WeeklyResetAt: now.Add(72 * time.Hour).Format(time.RFC3339),
			},
		},
		{
			ID: "healthy", Label: "Healthy", Tier: "ai_pro",
			Coding: model.CodingQuota{
				Status: "ready", RemainingPct: 80, WeeklyRemainingPct: 80, WindowHours: 5,
				ResetAt:       now.Add(2 * time.Hour).Format(time.RFC3339),
				WeeklyResetAt: now.Add(72 * time.Hour).Format(time.RFC3339),
			},
		},
	}, now, settings, "")
	if planFloor.CodingPlan.Recommended == nil || planFloor.CodingPlan.Recommended.Account.ID != "healthy" {
		t.Fatalf("expected healthy 80%%/2h to beat 5%%/2m sliver, got %+v", planFloor.CodingPlan.Recommended)
	}

	// 3. No artificial ready-vs-low cliff: weekly=18% expiring in 8h must beat weekly=25% with 6 days left.
	planNoCliff := BuildPlan([]model.Account{
		{
			ID: "low_expiring", Label: "ExpiringLow", Tier: "ai_pro",
			Coding: model.CodingQuota{
				Status: "low", RemainingPct: 100, WeeklyRemainingPct: 18, WindowHours: 5,
				WeeklyResetAt: now.Add(8 * time.Hour).Format(time.RFC3339),
			},
		},
		{
			ID: "ready_scarce", Label: "ScarceReady", Tier: "ai_pro",
			Coding: model.CodingQuota{
				Status: "ready", RemainingPct: 100, WeeklyRemainingPct: 25, WindowHours: 5,
				WeeklyResetAt: now.Add(144 * time.Hour).Format(time.RFC3339),
			},
		},
	}, now, settings, "")
	if planNoCliff.CodingPlan.Recommended == nil || planNoCliff.CodingPlan.Recommended.Account.ID != "low_expiring" {
		t.Fatalf("expected low_expiring (18%% in 8h) to beat ready_scarce (25%% in 6d), got %+v", planNoCliff.CodingPlan.Recommended)
	}

	// 4. Untouched 100% AI Pro baseline has exact PriorityWeight == 1.00.
	base := EvaluateAccount(model.Account{
		ID: "fresh", Label: "Fresh", Tier: "ai_pro",
		Coding: model.CodingQuota{Status: "ready", RemainingPct: 100, WeeklyRemainingPct: 100, WindowHours: 5},
	}, now, settings)
	if base.Coding.PriorityWeight != 1.0 || base.Coding.WeeklyDensity != 1.0 || base.Coding.FiveHourDensity != 1.0 {
		t.Fatalf("expected untouched AI Pro baseline to have 1.0 densities and weight, got %+v", base.Coding)
	}

	// 5. Partial-quota reset recovery: ready account whose 5h resetAt already passed recovers to 100%.
	recovered := EvaluateAccount(model.Account{
		ID: "rec", Label: "Rec", Tier: "ai_pro",
		Coding: model.CodingQuota{
			Status: "ready", RemainingPct: 72, WeeklyRemainingPct: 90, WindowHours: 5,
			ResetAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
		},
	}, now, settings)
	if recovered.Coding.RemainingPct != 100 || !recovered.Coding.AutoRecovered {
		t.Fatalf("expected elapsed 5h resetAt on ready account to auto-recover to 100%%, got %+v", recovered.Coding)
	}
}

func TestBuildPlan_StaleAccountKeepsRankingAndSurfacesCacheFlags(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	settings := model.DefaultSettings()

	accounts := []model.Account{
		{
			ID: "stale_top", Label: "缓存优先号", Tier: "ai_pro",
			Coding: model.CodingQuota{
				Status:             "ready",
				RemainingPct:       90,
				WeeklyRemainingPct: 95,
				WindowHours:        5,
				WeeklyResetAt:      now.Add(24 * time.Hour).Format(time.RFC3339),
				LastSyncedAt:       now.Add(-3 * time.Hour).Format(time.RFC3339),
				LastAttemptAt:      now.Add(-2 * time.Minute).Format(time.RFC3339),
				Stale:              true,
				StaleReason:        "额度面板 loading 超过 15.0s 未结束",
			},
		},
		{
			ID: "fresh_second", Label: "新鲜次选号", Tier: "ai_pro",
			Coding: model.CodingQuota{
				Status:             "ready",
				RemainingPct:       80,
				WeeklyRemainingPct: 80,
				WindowHours:        5,
				WeeklyResetAt:      now.Add(120 * time.Hour).Format(time.RFC3339),
				LastSyncedAt:       now.Add(-1 * time.Minute).Format(time.RFC3339),
			},
		},
	}

	plan := BuildPlan(accounts, now, settings, "")
	// Strategy 2-A: stale account still participates in ranking on its preserved cached values,
	// while clearly surfacing stale flags to Web UI and QQ Bot.
	if plan.CodingPlan.Recommended == nil || plan.CodingPlan.Recommended.Account.ID != "stale_top" {
		t.Fatalf("expected stale_top to stay #1 under 2-A ranking, got %+v", plan.CodingPlan.Recommended)
	}
	if !plan.CodingPlan.Recommended.Coding.Stale || !plan.CodingPlan.HasStaleAccounts || plan.Summary.CodingStaleCount != 1 {
		t.Fatalf("expected stale flags surfaced: recStale=%v hasStale=%v count=%d",
			plan.CodingPlan.Recommended.Coding.Stale, plan.CodingPlan.HasStaleAccounts, plan.Summary.CodingStaleCount)
	}
	if len(plan.Suggestions) == 0 || plan.Suggestions[0].Level != "warning" {
		t.Fatalf("expected warning suggestion when top recommendation is cached, got %+v", plan.Suggestions)
	}
}
