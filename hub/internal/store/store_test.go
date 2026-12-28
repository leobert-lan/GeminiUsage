package store

import (
	"path/filepath"
	"testing"
	"time"

	"gemini-usage-hub/internal/model"
)

func TestApplyReport_NeverFabricatesQuotasAndDerivesCleanLabel(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	// 1. Report with no parsed coding/video signals and auto node label pc_y90vkt
	acc, isNew, err := st.ApplyReport(model.ReportRequest{
		NodeID:    "pc_gl7ru8",
		NodeLabel: "pc_y90vkt",
		Account: model.ReportAccountInput{
			Email: "alice.dev@gmail.com",
			Label: "pc_y90vkt",
			Tier:  "ai_pro",
		},
	}, now)
	if err != nil || !isNew {
		t.Fatalf("apply empty report: isNew=%v err=%v", isNew, err)
	}
	if acc.Label != "alice.dev" {
		t.Fatalf("expected clean email prefix label, got %q", acc.Label)
	}
	if acc.Coding.Status != "unknown" || acc.Coding.RemainingPct != -1 || acc.Coding.WeeklyRemainingPct != -1 {
		t.Fatalf("expected unknown coding quota, got %+v", acc.Coding)
	}
	if acc.Video.Remaining != -1 {
		t.Fatalf("expected unknown video credits (-1), got %+v", acc.Video)
	}

	// 2. Subsequent report with real 5h + weekly quota + timers
	r5h := 86
	rWeek := 96
	cd5h := 217
	cdWeek := 2880
	acc2, _, err := st.ApplyReport(model.ReportRequest{
		NodeID: "pc_gl7ru8",
		Account: model.ReportAccountInput{
			Email: "alice.dev@gmail.com",
			Tier:  "ai_pro",
		},
		Coding: &model.ReportCodingInput{
			RemainingPct:          &r5h,
			WeeklyRemainingPct:    &rWeek,
			CooldownMinutes:       &cd5h,
			WeeklyCooldownMinutes: &cdWeek,
			Source:                "antigravity_web",
		},
	}, now)
	if err != nil {
		t.Fatalf("apply real report: %v", err)
	}
	if acc2.Coding.Status != "ready" || acc2.Coding.RemainingPct != 86 || acc2.Coding.WeeklyRemainingPct != 96 {
		t.Fatalf("unexpected coding quota: %+v", acc2.Coding)
	}
	if acc2.Coding.ResetAt == "" || acc2.Coding.WeeklyResetAt == "" {
		t.Fatalf("expected both ResetAt and WeeklyResetAt to be set: %+v", acc2.Coding)
	}

	// 3. Recovery to 100% without cooldown clears stale ResetAt
	full := 100
	acc3, _, err := st.ApplyReport(model.ReportRequest{
		NodeID:  "pc_gl7ru8",
		Account: model.ReportAccountInput{Email: "alice.dev@gmail.com"},
		Coding:  &model.ReportCodingInput{RemainingPct: &full, WeeklyRemainingPct: &full},
	}, now.Add(4*time.Hour))
	if err != nil {
		t.Fatalf("apply recovery report: %v", err)
	}
	if acc3.Coding.ResetAt != "" || acc3.Coding.WeeklyResetAt != "" {
		t.Fatalf("expected stale reset timers cleared on 100%% recovery, got resetAt=%q weeklyResetAt=%q", acc3.Coding.ResetAt, acc3.Coding.WeeklyResetAt)
	}
}

func TestUpsertAccount_PreservesExplicitZeroWeeklyQuota(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	saved, err := st.UpsertAccount(model.Account{
		Label: "主号",
		Email: "main@gmail.com",
		Tier:  "ai_pro",
		Coding: model.CodingQuota{
			RemainingPct:       60,
			WeeklyRemainingPct: 0,
		},
		Video: model.VideoQuota{Remaining: -1},
	}, now)
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if saved.Coding.WeeklyRemainingPct != 0 {
		t.Fatalf("expected explicit 0 weekly quota preserved, got %d", saved.Coding.WeeklyRemainingPct)
	}
	if saved.Coding.Status != "cooldown" {
		t.Fatalf("expected cooldown status when weekly quota is 0, got %q", saved.Coding.Status)
	}
}

func TestPollCommand_NewerRefreshAckSupersedesOlderStaleCommands(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t0 := time.Date(2026, 12, 25, 13, 0, 0, 0, time.UTC)

	oldCmd, _ := st.EnqueueCommand("all", "refresh_now", "web_ui", t0)
	newCmd, _ := st.EnqueueCommand("all", "refresh_now", "qq_bot", t0.Add(2*time.Minute))

	// First poll should return the newest command.
	got1 := st.PollCommand("pc_1", "work", "chrome_extension", "", t0.Add(3*time.Minute))
	if got1 == nil || got1.ID != newCmd.ID {
		t.Fatalf("expected newest cmd %s, got %+v", newCmd.ID, got1)
	}

	// Acking the newest command must supersede oldCmd so the next poll does not replay it.
	if err := st.AckCommand(newCmd.ID, "pc_1", "done", "ok", t0.Add(3*time.Minute+10*time.Second)); err != nil {
		t.Fatalf("ack: %v", err)
	}
	got2 := st.PollCommand("pc_1", "work", "chrome_extension", "", t0.Add(4*time.Minute))
	if got2 != nil {
		t.Fatalf("expected nil after newer refresh ack (old %s must be superseded), got %+v", oldCmd.ID, got2)
	}
}

func TestNodeManagement_RenamePinDeleteAndPruneOffline(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	// Register one old node and one active node.
	if _, _, err := st.ApplyReport(model.ReportRequest{
		NodeID:    "pc_old",
		NodeLabel: "pc_y90vkt",
		Account:   model.ReportAccountInput{Email: "alice@gmail.com"},
	}, t0); err != nil {
		t.Fatalf("report old: %v", err)
	}
	t1 := t0.Add(2 * time.Hour)
	if _, _, err := st.ApplyReport(model.ReportRequest{
		NodeID:    "pc_active",
		NodeLabel: "pc_work",
		Account:   model.ReportAccountInput{Email: "bob@gmail.com"},
	}, t1); err != nil {
		t.Fatalf("report active: %v", err)
	}

	// Rename active node and ensure subsequent heartbeat does not overwrite the pinned label.
	renamed, err := st.RenameNode("pc_active", "公司台式机 · Bob", t1.Add(time.Minute))
	if err != nil || renamed == nil || renamed.Label != "公司台式机 · Bob" || !renamed.LabelPinned {
		t.Fatalf("unexpected rename result: %+v err=%v", renamed, err)
	}
	st.TouchNode("pc_active", "pc_work", "chrome_extension", "bob@gmail.com", t1.Add(2*time.Minute))
	_, nodesAfterTouch := st.Snapshot(t1.Add(2 * time.Minute))
	for _, n := range nodesAfterTouch {
		if n.NodeID == "pc_active" && n.Label != "公司台式机 · Bob" {
			t.Fatalf("expected pinned node label to survive TouchNode, got %q", n.Label)
		}
	}

	// Prune offline removes pc_old and keeps online pc_active.
	pruned, err := st.PruneOfflineNodes(t1.Add(2 * time.Minute))
	if err != nil || len(pruned) != 1 || pruned[0] != "pc_old" {
		t.Fatalf("expected [pc_old] pruned, got %v err=%v", pruned, err)
	}
	snap, nodesAfterPrune := st.Snapshot(t1.Add(2 * time.Minute))
	if len(nodesAfterPrune) != 1 || nodesAfterPrune[0].NodeID != "pc_active" {
		t.Fatalf("expected only pc_active remaining, got %+v", nodesAfterPrune)
	}
	for _, acc := range snap.Accounts {
		if acc.Email == "alice@gmail.com" && acc.LastNodeID != "" {
			t.Fatalf("expected dangling LastNodeID cleared, got %q", acc.LastNodeID)
		}
	}

	// Delete remaining node explicitly.
	ok, err := st.DeleteNode("pc_active", t1.Add(3*time.Minute))
	if err != nil || !ok {
		t.Fatalf("delete pc_active: ok=%v err=%v", ok, err)
	}
	_, nodesAfterDelete := st.Snapshot(t1.Add(3 * time.Minute))
	if len(nodesAfterDelete) != 0 {
		t.Fatalf("expected 0 nodes after delete, got %d", len(nodesAfterDelete))
	}
}

func TestApplyReport_StalePreservesOldValuesAndRecoversOnFresh(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	// 1. Confirmed fresh capture
	r5h, rWeek := 86, 96
	freshTrue := true
	acc1, _, err := st.ApplyReport(model.ReportRequest{
		NodeID:    "pc_main",
		NodeLabel: "办公电脑",
		Account:   model.ReportAccountInput{Email: "alice@gmail.com", Tier: "ai_pro"},
		Coding: &model.ReportCodingInput{
			RemainingPct:       &r5h,
			WeeklyRemainingPct: &rWeek,
			Source:             "antigravity_web",
			Fresh:              &freshTrue,
			FreshStatus:        "fresh",
		},
	}, t0)
	if err != nil {
		t.Fatalf("fresh report: %v", err)
	}
	if acc1.Coding.Stale || acc1.Coding.RemainingPct != 86 || acc1.Coding.WeeklyRemainingPct != 96 {
		t.Fatalf("unexpected initial fresh coding: %+v", acc1.Coding)
	}

	// 2. Stale capture (loading timeout) MUST preserve old percentages & LastSyncedAt even if dummy values were sent
	t1 := t0.Add(2 * time.Hour)
	bad5h, badWeek := 10, 20
	freshFalse := false
	acc2, _, err := st.ApplyReport(model.ReportRequest{
		NodeID:  "pc_main",
		Account: model.ReportAccountInput{Email: "alice@gmail.com"},
		Coding: &model.ReportCodingInput{
			RemainingPct:       &bad5h,
			WeeklyRemainingPct: &badWeek,
			Source:             "antigravity_web",
			Fresh:              &freshFalse,
			FreshStatus:        "stale_loading_timeout",
			StaleReason:        "额度面板 loading 超过 15.0s 未结束，当前页面仅为旧缓存",
		},
	}, t1)
	if err != nil {
		t.Fatalf("stale report: %v", err)
	}
	if !acc2.Coding.Stale {
		t.Fatalf("expected Stale=true after failed capture")
	}
	if acc2.Coding.RemainingPct != 86 || acc2.Coding.WeeklyRemainingPct != 96 {
		t.Fatalf("stale capture must preserve old quota (86/96), got %d/%d", acc2.Coding.RemainingPct, acc2.Coding.WeeklyRemainingPct)
	}
	if acc2.Coding.LastSyncedAt != t0.Format(time.RFC3339) {
		t.Fatalf("stale capture must not advance LastSyncedAt, got %q want %q", acc2.Coding.LastSyncedAt, t0.Format(time.RFC3339))
	}
	if acc2.Coding.LastAttemptAt != t1.Format(time.RFC3339) {
		t.Fatalf("expected LastAttemptAt=%q, got %q", t1.Format(time.RFC3339), acc2.Coding.LastAttemptAt)
	}
	_, nodes1 := st.Snapshot(t1)
	if len(nodes1) != 1 || nodes1[0].LastStatus != "warn" {
		t.Fatalf("expected node status=warn on stale report, got %+v", nodes1)
	}

	// 3. Login-expired stale report with empty email maps to same node's account without creating a duplicate
	t2 := t1.Add(30 * time.Minute)
	_, isNewLogin, err := st.ApplyReport(model.ReportRequest{
		NodeID:  "pc_main",
		Account: model.ReportAccountInput{Email: ""},
		Coding: &model.ReportCodingInput{
			Source:      "antigravity_web",
			Fresh:       &freshFalse,
			FreshStatus: "login_required",
			StaleReason: "跳转到登录/验证页，请先在本 Profile 手动登录",
		},
	}, t2)
	if err != nil || isNewLogin {
		t.Fatalf("expected login-expired stale report to match existing account (isNew=%v, err=%v)", isNewLogin, err)
	}
	snap2, _ := st.Snapshot(t2)
	if len(snap2.Accounts) != 1 || snap2.Accounts[0].Coding.RemainingPct != 86 || !snap2.Accounts[0].Coding.Stale {
		t.Fatalf("unexpected accounts after email-less stale report: %+v", snap2.Accounts)
	}

	// 4. Subsequent fresh report updates values and clears stale state
	t3 := t2.Add(30 * time.Minute)
	new5h, newWeek := 72, 90
	acc3, _, err := st.ApplyReport(model.ReportRequest{
		NodeID:  "pc_main",
		Account: model.ReportAccountInput{Email: "alice@gmail.com"},
		Coding: &model.ReportCodingInput{
			RemainingPct:       &new5h,
			WeeklyRemainingPct: &newWeek,
			Source:             "antigravity_web",
			Fresh:              &freshTrue,
			FreshStatus:        "fresh",
		},
	}, t3)
	if err != nil {
		t.Fatalf("recovery fresh report: %v", err)
	}
	if acc3.Coding.Stale || acc3.Coding.StaleReason != "" || acc3.Coding.RemainingPct != 72 || acc3.Coding.WeeklyRemainingPct != 90 {
		t.Fatalf("expected stale cleared and new quota applied, got %+v", acc3.Coding)
	}
	if acc3.Coding.LastSyncedAt != t3.Format(time.RFC3339) {
		t.Fatalf("expected LastSyncedAt updated to %q, got %q", t3.Format(time.RFC3339), acc3.Coding.LastSyncedAt)
	}
}

func TestApplyReport_CLIAuthoritativeGuardIgnoresStaleWebReport(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	freshTrue := true
	freshFalse := false

	// 1. WSL agy CLI reports authoritative fresh coding quota
	c5h, cw := 91, 88
	acc1, _, err := st.ApplyReport(model.ReportRequest{
		NodeID:        "wsl_leo",
		NodeLabel:     "WSL · leobert.lan93",
		CollectorType: "wsl_agy",
		Account:       model.ReportAccountInput{Email: "leobert.lan93@gmail.com", Tier: "ai_pro"},
		Coding: &model.ReportCodingInput{
			RemainingPct:       &c5h,
			WeeklyRemainingPct: &cw,
			Source:             "agy_cli",
			Fresh:              &freshTrue,
			FreshStatus:        "fresh",
		},
	}, t0)
	if err != nil {
		t.Fatalf("cli report: %v", err)
	}
	if acc1.Coding.Source != "agy_cli" || acc1.Coding.Stale || acc1.Coding.RemainingPct != 91 {
		t.Fatalf("unexpected cli state: %+v", acc1.Coding)
	}

	// 2. Legacy Chrome extension sends stale antigravity_web error + fresh Flow video credits
	t1 := t0.Add(15 * time.Minute)
	vidRem := 1050
	acc2, _, err := st.ApplyReport(model.ReportRequest{
		NodeID:        "pc_6rxado",
		CollectorType: "chrome_extension",
		Account:       model.ReportAccountInput{Email: "leobert.lan93@gmail.com"},
		Coding: &model.ReportCodingInput{
			Source:      "antigravity_web",
			Fresh:       &freshFalse,
			FreshStatus: "no_panel",
			StaleReason: "未找到 Antigravity 额度面板",
		},
		Video: &model.ReportVideoInput{
			Remaining: &vidRem,
			ResetDate: "2027-01-09",
			Source:    "flow_web",
		},
	}, t1)
	if err != nil {
		t.Fatalf("chrome report: %v", err)
	}
	// Coding quota must remain fresh & untouched by stale web report
	if acc2.Coding.Stale || acc2.Coding.RemainingPct != 91 || acc2.Coding.WeeklyRemainingPct != 88 || acc2.Coding.Source != "agy_cli" {
		t.Fatalf("stale web report must not pollute authoritative agy_cli quota: %+v", acc2.Coding)
	}
	// Video credits from Flow must still merge cleanly
	if acc2.Video.Remaining != 1050 || acc2.Video.ResetDate != "2027-01-09" {
		t.Fatalf("expected Flow video credits merged cleanly, got %+v", acc2.Video)
	}
}

func TestSyncWSLNodes_RegistersAndCleansDisabledProfiles(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	cfg := model.WSLSettings{
		Enabled: true,
		Distro:  "GeminiAgyWSL",
		Profiles: []model.WSLProfile{
			{ID: "leo", Email: "leobert.lan93@gmail.com", Label: "leo", Enabled: true},
			{ID: "bob", Email: "boblan9212@gmail.com", Label: "bob", Enabled: false},
		},
	}
	st.SyncWSLNodes(cfg, t0)
	_, nodes := st.Snapshot(t0)
	if len(nodes) != 1 || nodes[0].NodeID != "wsl_leo" || nodes[0].CollectorType != "wsl_agy" || !nodes[0].Online {
		t.Fatalf("expected 1 active wsl_leo node, got %+v", nodes)
	}

	// Disabling WSL cleans up wsl_agy nodes
	cfg.Enabled = false
	st.SyncWSLNodes(cfg, t0.Add(time.Minute))
	_, nodes2 := st.Snapshot(t0.Add(time.Minute))
	if len(nodes2) != 0 {
		t.Fatalf("expected wsl nodes removed when disabled, got %+v", nodes2)
	}
}
