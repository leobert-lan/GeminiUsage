package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"gemini-usage-hub/internal/model"
	"gemini-usage-hub/internal/store"
)

func TestServer_EndToEndRemoteTriggerReportAndETagCache(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "hub.json")
	st, err := store.Open(tmpFile)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	srv, err := New(st, nil, nil, "my-secret")
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	fixedNow := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	srv.Now = func() time.Time { return fixedNow }

	// 1. Static asset returns ETag + gzip and 304 Not Modified on second fetch
	reqStatic := httptest.NewRequest(http.MethodGet, "/", nil)
	reqStatic.Header.Set("Accept-Encoding", "gzip")
	recStatic := httptest.NewRecorder()
	srv.ServeHTTP(recStatic, reqStatic)
	if recStatic.Code != http.StatusOK {
		t.Fatalf("expected 200 for /, got %d", recStatic.Code)
	}
	if recStatic.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip static asset")
	}
	etag := recStatic.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected non-empty ETag for static asset")
	}
	reqStatic304 := httptest.NewRequest(http.MethodGet, "/", nil)
	reqStatic304.Header.Set("If-None-Match", etag)
	recStatic304 := httptest.NewRecorder()
	srv.ServeHTTP(recStatic304, reqStatic304)
	if recStatic304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified, got %d", recStatic304.Code)
	}

	// 2. Unauthorized API request is rejected
	recUnauth := httptest.NewRecorder()
	srv.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodGet, "/api/snapshot", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", recUnauth.Code)
	}

	// 3. Phone triggers remote refresh command
	reqTrig := httptest.NewRequest(http.MethodPost, "/api/commands/trigger", bytes.NewBufferString(`{"targetNodeId":"all","action":"refresh_now"}`))
	reqTrig.Header.Set("X-Hub-Token", "my-secret")
	recTrig := httptest.NewRecorder()
	srv.ServeHTTP(recTrig, reqTrig)
	if recTrig.Code != http.StatusOK {
		t.Fatalf("trigger failed: %d %s", recTrig.Code, recTrig.Body.String())
	}

	// 4. Office PC Chrome extension polls and receives the command
	reqPoll := httptest.NewRequest(http.MethodGet, "/api/commands/poll?nodeId=office-pc-1&label=Office", nil)
	reqPoll.Header.Set("X-Hub-Token", "my-secret")
	recPoll := httptest.NewRecorder()
	srv.ServeHTTP(recPoll, reqPoll)
	var pollResp struct {
		OK      bool                 `json:"ok"`
		Command *model.RemoteCommand `json:"command"`
	}
	if err := json.Unmarshal(recPoll.Body.Bytes(), &pollResp); err != nil || pollResp.Command == nil {
		t.Fatalf("expected command on poll, got %s", recPoll.Body.String())
	}

	// 5. Office PC reports fresh Antigravity + Flow balances back to Hub (auto-acking command)
	remCoding := 84
	remWeek := 72
	remVideo := 880
	totVideo := 1000
	repBody, _ := json.Marshal(model.ReportRequest{
		NodeID:    "office-pc-1",
		NodeLabel: "办公电脑 · 主号",
		Account:   model.ReportAccountInput{Email: "alice@gmail.com", Label: "主号", Tier: "ai_pro"},
		Coding: &model.ReportCodingInput{
			RemainingPct:       &remCoding,
			WeeklyRemainingPct: &remWeek,
			Models:             []model.ModelQuotaItem{{Name: "Gemini Neon", RemainingPct: 84}},
			Source:             "antigravity_web",
		},
		Video: &model.ReportVideoInput{
			Remaining:    &remVideo,
			MonthlyTotal: &totVideo,
			ResetDate:    "2026-12-29",
			Source:       "flow_web",
		},
		CommandID: pollResp.Command.ID,
	})
	reqRep := httptest.NewRequest(http.MethodPost, "/api/report", bytes.NewReader(repBody))
	reqRep.Header.Set("X-Hub-Token", "my-secret")
	recRep := httptest.NewRecorder()
	srv.ServeHTTP(recRep, reqRep)
	if recRep.Code != http.StatusOK {
		t.Fatalf("report failed: %d %s", recRep.Code, recRep.Body.String())
	}

	// 6. Second poll should now return null command (already acked)
	recPoll2 := httptest.NewRecorder()
	srv.ServeHTTP(recPoll2, reqPoll)
	var pollResp2 struct {
		Command *model.RemoteCommand `json:"command"`
	}
	_ = json.Unmarshal(recPoll2.Body.Bytes(), &pollResp2)
	if pollResp2.Command != nil {
		t.Fatalf("expected command to be acked and cleared, got %+v", pollResp2.Command)
	}

	// 7. Snapshot returns evaluated plan and caches cleanly via ETag
	reqSnap := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	reqSnap.Header.Set("X-Hub-Token", "my-secret")
	recSnap := httptest.NewRecorder()
	srv.ServeHTTP(recSnap, reqSnap)
	if recSnap.Code != http.StatusOK {
		t.Fatalf("snapshot failed: %d", recSnap.Code)
	}
	snapEtag := recSnap.Header().Get("ETag")
	reqSnap304 := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	reqSnap304.Header.Set("X-Hub-Token", "my-secret")
	reqSnap304.Header.Set("If-None-Match", snapEtag)
	recSnap304 := httptest.NewRecorder()
	srv.ServeHTTP(recSnap304, reqSnap304)
	if recSnap304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for unchanged snapshot, got %d", recSnap304.Code)
	}
}
