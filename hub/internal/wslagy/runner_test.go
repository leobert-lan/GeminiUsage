package wslagy

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gemini-usage-hub/internal/model"
)

func TestParseUsageOutput_RealAgy164JSON(t *testing.T) {
	now := time.Date(2026, 12, 28, 3, 29, 0, 0, time.UTC)
	raw := `{"conversation_id":"","status":"SUCCESS","response":"Gemini Models\tWeekly Limit Remaining\t82%\t2026-12-30T15:35:47Z\nGemini Models\tFive Hour Limit Remaining\t56%\t2026-12-28T06:29:16Z\nClaude and GPT models\tWeekly Limit Remaining\t100%\t\nClaude and GPT models\tFive Hour Limit Remaining\t100%\t\n","duration_seconds":0,"num_turns":0,"usage":{"input_tokens":0,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":0,"total_tokens":0},"command":{"name":"usage","data":{"description":"Within each group, models share a weekly limit and a 5-hour limit.","groups":[{"name":"Gemini Models","description":"Models within this group: Gemini Neon, Gemini Carbon, Gemini Helium, Gemini Hydrogen, Orchestrator (Neon), Orchestrator (Carbon)","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","description":"You have used some of your weekly limit, it will fully refresh in 2 days, 12 hours.","window":"weekly","remaining_fraction":0.8218995928764343,"reset_time":"2026-12-30T15:35:47Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","description":"You have used some of your 5-hour limit, it will fully refresh in 3 hours.","window":"5h","remaining_fraction":0.5614617466926575,"reset_time":"2026-12-28T06:29:16Z"}]},{"name":"Claude and GPT models","description":"Models within this group: Claude Opus 5.5, Claude Sonnet 5.5","buckets":[{"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":1},{"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":1}]}]}}}`

	got := ParseUsageOutput(raw, "", nil, now)
	if !got.Fresh || got.FreshStatus != "fresh" {
		t.Fatalf("expected fresh=true, got %+v", got)
	}
	if got.RemainingPct == nil || *got.RemainingPct != 56 {
		t.Fatalf("expected 5h=56%%, got %v", got.RemainingPct)
	}
	if got.WeeklyRemainingPct == nil || *got.WeeklyRemainingPct != 82 {
		t.Fatalf("expected weekly=82%%, got %v", got.WeeklyRemainingPct)
	}
	if got.ResetAt != "2026-12-28T06:29:16Z" || got.WeeklyResetAt != "2026-12-30T15:35:47Z" {
		t.Fatalf("unexpected reset timestamps: 5h=%q week=%q", got.ResetAt, got.WeeklyResetAt)
	}
	if len(got.Models) != 2 {
		t.Fatalf("expected 2 model groups, got %+v", got.Models)
	}
	if got.Models[0].Name != "Gemini Models" || got.Models[0].RemainingPct != 56 || got.Models[0].WeeklyRemainingPct == nil || *got.Models[0].WeeklyRemainingPct != 82 {
		t.Fatalf("unexpected Gemini Models item: %+v", got.Models[0])
	}
	if got.Models[1].Name != "Claude and GPT models" || got.Models[1].RemainingPct != 100 || got.Models[1].WeeklyRemainingPct == nil || *got.Models[1].WeeklyRemainingPct != 100 {
		t.Fatalf("unexpected Claude and GPT item: %+v", got.Models[1])
	}
	if !strings.Contains(got.RawExcerpt, "Gemini Models") || !strings.Contains(got.RawExcerpt, "82%") {
		t.Fatalf("expected clean TSV excerpt, got %q", got.RawExcerpt)
	}
}

func TestParseUsageOutput_StructuredJSON(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	raw := `{
		"email": "leobert.lan93@gmail.com",
		"plan": "Google AI Pro",
		"quotas": [
			{"model_group": "Gemini Models", "limit": "5-hour limit", "remaining_percentage": 96, "reset_time": "2026-12-28T14:55:00Z"},
			{"model_group": "Gemini Models", "limit": "Weekly limit", "remaining_percentage": 94, "reset_time": "2026-12-30T15:33:00Z"},
			{"model_group": "Claude and GPT models", "limit": "5-hour limit", "remaining_percentage": 100},
			{"model_group": "Claude and GPT models", "limit": "Weekly limit", "remaining_percentage": 100}
		]
	}`

	got := ParseUsageOutput(raw, "", nil, now)
	if !got.Fresh {
		t.Fatalf("expected fresh=true, got %+v", got)
	}
	if got.Email != "leobert.lan93@gmail.com" || got.Tier != "ai_pro" {
		t.Fatalf("unexpected metadata: email=%q tier=%q", got.Email, got.Tier)
	}
	if got.RemainingPct == nil || *got.RemainingPct != 96 || got.WeeklyRemainingPct == nil || *got.WeeklyRemainingPct != 94 {
		t.Fatalf("unexpected coding pcts: 5h=%v week=%v", got.RemainingPct, got.WeeklyRemainingPct)
	}
	if got.ResetAt != "2026-12-28T14:55:00Z" || got.WeeklyResetAt != "2026-12-30T15:33:00Z" {
		t.Fatalf("unexpected reset times: 5h=%q week=%q", got.ResetAt, got.WeeklyResetAt)
	}
	if len(got.Models) != 2 || got.Models[0].Name != "Gemini Models" || got.Models[1].Name != "Claude and GPT models" {
		t.Fatalf("unexpected models breakdown: %+v", got.Models)
	}
}

func TestParseUsageOutput_HeadlessEnvelopeTextTable(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	raw := `{
		"conversation_id": "",
		"status": "SUCCESS",
		"response": "Model Group              Limit          Remaining   Resets\nGemini Models            5-hour limit   67% left    4h 12m\nGemini Models            Weekly limit   56% left    2d 9h\nClaude and GPT models    5-hour limit   100% left   -\nClaude and GPT models    Weekly limit   100% left   -\n",
		"duration_seconds": 0.85,
		"num_turns": 0
	}`

	got := ParseUsageOutput(raw, "", nil, now)
	if !got.Fresh {
		t.Fatalf("expected fresh=true from envelope response, got %+v", got)
	}
	if got.RemainingPct == nil || *got.RemainingPct != 67 || got.WeeklyRemainingPct == nil || *got.WeeklyRemainingPct != 56 {
		t.Fatalf("unexpected coding pcts: 5h=%v week=%v", got.RemainingPct, got.WeeklyRemainingPct)
	}
	if got.CooldownMinutes == nil || *got.CooldownMinutes != 252 {
		t.Fatalf("expected 5h cooldown 252m, got %v", got.CooldownMinutes)
	}
	if got.WeeklyCooldownMinutes == nil || *got.WeeklyCooldownMinutes != (2*24*60+9*60) {
		t.Fatalf("expected weekly cooldown 3420m, got %v", got.WeeklyCooldownMinutes)
	}
	if len(got.Models) != 2 {
		t.Fatalf("expected 2 model groups, got %+v", got.Models)
	}
}

func TestParseUsageOutput_UnauthenticatedSignInError(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	got := ParseUsageOutput("", "Error: Please sign in to view account usage. Launch the CLI without arguments to sign in.", errors.New("exit status 1"), now)
	if got.Fresh || !got.NeedsLogin || got.FreshStatus != "login_required" {
		t.Fatalf("expected login_required, got %+v", got)
	}
}

type mockExec struct {
	fn func(distro string, args []string) ExecResult
}

func (m mockExec) Run(_ context.Context, distro string, args ...string) ExecResult {
	return m.fn(distro, args)
}

func TestRunner_RefreshProfilesAndDiagnose(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	r := NewRunner(mockExec{
		fn: func(distro string, args []string) ExecResult {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "--version") {
				return ExecResult{Stdout: "1.6.4"}
			}
			if strings.Contains(joined, "login --status") {
				if strings.Contains(joined, "HOME=/var/lib/agy-profiles/leo") {
					return ExecResult{Stdout: "Signed in as leobert.lan93@gmail.com"}
				}
				return ExecResult{Stderr: "Error: not signed in; run 'agy login' to sign in", ExitCode: 1, Err: errors.New("exit 1")}
			}
			if strings.Contains(joined, "HOME=/var/lib/agy-profiles/leo") {
				return ExecResult{
					Stdout: `{"quotas":[{"modelGroup":"Gemini Models","limit":"5h","remainingPct":92,"resetTime":"2026-12-28T13:00:00Z"},{"modelGroup":"Gemini Models","limit":"weekly","remainingPct":85,"resetTime":"2026-12-31T00:00:00Z"}]}`,
				}
			}
			return ExecResult{
				Stderr:   "Error: Please sign in to view account usage.",
				ExitCode: 1,
				Err:      errors.New("exit 1"),
			}
		},
	})
	r.Now = func() time.Time { return now }

	cfg := model.WSLSettings{
		Enabled:        true,
		Distro:         "GeminiAgyWSL",
		BinaryPath:     "/usr/local/bin/agy",
		ProfilesRoot:   "/var/lib/agy-profiles",
		TimeoutSeconds: 20,
		Profiles: []model.WSLProfile{
			{ID: "leo", Email: "leobert.lan93@gmail.com", Label: "leobert.lan93", Tier: "ai_pro", Enabled: true},
			{ID: "bob", Email: "boblan9212@gmail.com", Label: "boblan9212", Tier: "ai_pro", Enabled: true},
		},
	}

	st := r.Diagnose(context.Background(), cfg)
	if !st.DistroReady || !st.BinaryReady || st.AgyVersion != "1.6.4" {
		t.Fatalf("unexpected diagnose status: %+v", st)
	}
	if len(st.Profiles) != 2 || !st.Profiles[0].Authenticated || st.Profiles[1].Authenticated {
		t.Fatalf("expected leo authed and bob unauthed, got %+v", st.Profiles)
	}

	results := r.RefreshProfiles(context.Background(), cfg, "all", "cmd_1")
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	if !results[0].Fresh || results[0].Report.Coding == nil || *results[0].Report.Coding.RemainingPct != 92 || *results[0].Report.Coding.WeeklyRemainingPct != 85 {
		t.Fatalf("unexpected leo result: %+v", results[0])
	}
	if results[1].Fresh || !results[1].NeedsLogin || !strings.Contains(results[1].Report.Coding.StaleReason, "wsl-agy.ps1 login bob") {
		t.Fatalf("unexpected bob unauthed result: %+v", results[1])
	}
}

func TestRunner_SingleflightCoalescesConcurrentRefresh(t *testing.T) {
	now := time.Date(2026, 12, 28, 3, 29, 0, 0, time.UTC)
	var execCount atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{}, 1)

	r := NewRunner(mockExec{
		fn: func(_ string, _ []string) ExecResult {
			execCount.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			<-gate
			return ExecResult{
				Stdout: `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.82},{"id":"gemini-5h","window":"5h","remaining_fraction":0.56}]}]}}}`,
			}
		},
	})
	r.Now = func() time.Time { return now }

	cfg := model.WSLSettings{Enabled: true, Distro: "GeminiAgyWSL", BinaryPath: "/usr/local/bin/agy", TimeoutSeconds: 10}
	prof := model.WSLProfile{ID: "leo", Email: "leobert.lan93@gmail.com", Enabled: true}

	var wg sync.WaitGroup
	var res1, res2 ProfileRefreshResult
	wg.Add(2)
	go func() {
		defer wg.Done()
		res1 = r.RefreshProfile(context.Background(), cfg, prof, "cmd_1")
	}()
	<-started
	go func() {
		defer wg.Done()
		res2 = r.RefreshProfile(context.Background(), cfg, prof, "cmd_2")
	}()
	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()

	if execCount.Load() != 1 {
		t.Fatalf("expected singleflight to invoke WSL once, got %d", execCount.Load())
	}
	if !res1.Fresh || !res2.Fresh {
		t.Fatalf("expected both callers to receive fresh coalesced results, got res1=%+v res2=%+v", res1, res2)
	}
	if res1.Report.CommandID != "cmd_1" || res2.Report.CommandID != "cmd_2" {
		t.Fatalf("expected each caller to keep its own CommandID, got %q / %q", res1.Report.CommandID, res2.Report.CommandID)
	}
}
