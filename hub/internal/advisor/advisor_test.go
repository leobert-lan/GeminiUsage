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
