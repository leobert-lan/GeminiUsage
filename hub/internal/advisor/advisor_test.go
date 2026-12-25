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
