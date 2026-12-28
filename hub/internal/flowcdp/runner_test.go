package flowcdp

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gemini-usage-hub/internal/model"
)

func TestParseFlowPage_ChineseFlowRealExcerpt(t *testing.T) {
	now := time.Date(2026, 12, 28, 11, 45, 0, 0, time.FixedZone("CST", 8*3600))
	text := "PRO\n1,050 个 Google Flow 点数\n重置时间：1月9日22:17\n"
	got := ParseFlowPage(
		"https://labs.google/fx/tools/flow",
		text,
		[]string{"Google 账号：leobert.lan93@gmail.com"},
		now,
	)
	if !got.OK || got.NeedsLogin {
		t.Fatalf("expected OK=true, got %+v", got)
	}
	if got.Remaining == nil || *got.Remaining != 1050 {
		t.Fatalf("expected remaining=1050, got %v", got.Remaining)
	}
	if got.ResetDate != "2027-01-09" {
		t.Fatalf("expected resetDate=2027-01-09, got %q", got.ResetDate)
	}
	if got.Email != "leobert.lan93@gmail.com" {
		t.Fatalf("expected email extracted from hint, got %q", got.Email)
	}
}

func TestParseFlowPage_EnglishFractionAndActivityDeltaGuard(t *testing.T) {
	now := time.Date(2026, 12, 28, 11, 45, 0, 0, time.UTC)
	text := "Google One AI Credits\n840 / 1,000 monthly AI credits\nResets on Jan 18\nDec 27 -50 credits Veo 3\nDec 26 -10 credits Veo Fast\n"
	got := ParseFlowPage("https://labs.google/fx/tools/flow", text, nil, now)
	if !got.OK {
		t.Fatalf("expected OK=true, got %+v", got)
	}
	if got.Remaining == nil || *got.Remaining != 840 || got.MonthlyTotal == nil || *got.MonthlyTotal != 1000 {
		t.Fatalf("expected 840/1000, got %v/%v", got.Remaining, got.MonthlyTotal)
	}
	if got.ResetDate != "2027-01-18" {
		t.Fatalf("expected 2027-01-18, got %q", got.ResetDate)
	}
}

func TestParseFlowPage_DetectsLoginRedirect(t *testing.T) {
	now := time.Date(2026, 12, 28, 11, 45, 0, 0, time.UTC)
	got := ParseFlowPage("https://accounts.google.com/v3/signin/identifier", "Sign in", nil, now)
	if got.OK || !got.NeedsLogin {
		t.Fatalf("expected NeedsLogin=true, got %+v", got)
	}
}

type mockFetcher struct {
	fn func(chromePath, profileDir, targetURL string) (PageSnapshot, error)
}

func (m mockFetcher) Fetch(_ context.Context, chromePath, profileDir, targetURL string) (PageSnapshot, error) {
	return m.fn(chromePath, profileDir, targetURL)
}

func TestRunner_SingleflightAndReportMergeContract(t *testing.T) {
	tmp := t.TempDir()
	fakeChrome := filepath.Join(tmp, "chrome.exe")
	_ = os.WriteFile(fakeChrome, []byte("stub"), 0o755)
	profDir := filepath.Join(tmp, "flow-profiles", "leo", "Default")
	_ = os.MkdirAll(profDir, 0o755)
	_ = os.WriteFile(filepath.Join(profDir, "Preferences"), []byte("{}"), 0o644)

	var calls atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{}, 1)

	r := NewRunner(tmp, mockFetcher{
		fn: func(_, _, _ string) (PageSnapshot, error) {
			calls.Add(1)
			select {
			case started <- struct{}{}:
			default:
			}
			<-gate
			return PageSnapshot{
				URL:  "https://labs.google/fx/tools/flow",
				Text: "PRO\n1,050 个 Google Flow 点数\n重置时间：1月9日22:17",
			}, nil
		},
	})
	r.Now = func() time.Time { return time.Date(2026, 12, 28, 11, 45, 0, 0, time.FixedZone("CST", 8*3600)) }

	cfg := model.FlowSettings{Enabled: true, ChromePath: fakeChrome, TimeoutSeconds: 15}
	prof := model.WSLProfile{ID: "leo", Email: "leobert.lan93@gmail.com", Label: "leobert.lan93", Tier: "ai_pro", Enabled: true}

	var wg sync.WaitGroup
	var res1, res2 ProfileRefreshResult
	wg.Add(2)
	go func() { defer wg.Done(); res1 = r.RefreshProfile(context.Background(), cfg, prof) }()
	<-started
	go func() { defer wg.Done(); res2 = r.RefreshProfile(context.Background(), cfg, prof) }()
	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("expected singleflight to invoke Chrome once, got %d", calls.Load())
	}
	if !res1.OK || !res2.OK || res1.Report.Video == nil || *res1.Report.Video.Remaining != 1050 || res1.Report.Video.ResetDate != "2027-01-09" {
		t.Fatalf("unexpected coalesced result: res1=%+v res2=%+v", res1, res2)
	}
	if res1.Report.Coding != nil {
		t.Fatalf("flow report must leave Coding=nil so agy_cli coding quota is untouched")
	}
}
