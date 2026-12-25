package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gemini-usage-hub/internal/model"
	"gemini-usage-hub/internal/notify"
	"gemini-usage-hub/internal/qqbot"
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

func TestServer_QQBotBindQuotaAndAsyncRefresh(t *testing.T) {
	type sentReply struct {
		OpenID  string
		Content string
		MsgID   string
		MsgSeq  int
	}
	var mu sync.Mutex
	var replies []sentReply
	replyCh := make(chan sentReply, 10)

	qqAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/getAppAccessToken":
			_, _ = w.Write([]byte(`{"access_token":"chat-tok","expires_in":7200}`))
		case strings.HasPrefix(r.URL.Path, "/v2/users/") && strings.HasSuffix(r.URL.Path, "/messages"):
			openID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v2/users/"), "/messages")
			var body struct {
				Content string `json:"content"`
				MsgID   string `json:"msg_id"`
				MsgSeq  int    `json:"msg_seq"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			rec := sentReply{OpenID: openID, Content: body.Content, MsgID: body.MsgID, MsgSeq: body.MsgSeq}
			mu.Lock()
			replies = append(replies, rec)
			mu.Unlock()
			replyCh <- rec
			_, _ = w.Write([]byte(`{"id":"ok-reply"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer qqAPI.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "hub.json"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	disp := notify.New()
	disp.QQBot.TokenURL = qqAPI.URL + "/app/getAppAccessToken"

	srv, err := New(st, disp, nil, "")
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	fixedNow := time.Date(2026, 12, 25, 13, 30, 0, 0, time.UTC)
	srv.Now = func() time.Time { return fixedNow }
	srv.QQRefreshTimeout = 3 * time.Second
	srv.QQRefreshSettle = 50 * time.Millisecond

	// Configure QQBot enabled without TargetOpenID yet.
	settings := st.Settings()
	settings.Notify.QQBot = model.QQBotConfig{
		Enabled:    true,
		AppID:      "1020001",
		AppSecret:  "secret-1",
		TargetType: "c2c",
		APIBaseURL: qqAPI.URL,
	}
	if err := st.UpdateSettings(settings, fixedNow); err != nil {
		t.Fatalf("update settings: %v", err)
	}

	// 1. Unbound user sends "额度" -> prompted to bind first.
	srv.HandleQQBotMessage(context.Background(), qqbot.InboundMessage{
		Scene:   qqbot.SceneC2C,
		OpenID:  "OWNER_OPENID",
		MsgID:   "m-1",
		Content: "额度",
	})
	r1 := <-replyCh
	if !strings.Contains(r1.Content, "绑定") || r1.MsgSeq != 1 {
		t.Fatalf("expected bind prompt, got %+v", r1)
	}

	// 2. Owner sends "绑定" -> atomically persisted as TargetOpenID.
	srv.HandleQQBotMessage(context.Background(), qqbot.InboundMessage{
		Scene:   qqbot.SceneC2C,
		OpenID:  "OWNER_OPENID",
		MsgID:   "m-2",
		Content: "绑定",
	})
	r2 := <-replyCh
	if !strings.Contains(r2.Content, "绑定成功") {
		t.Fatalf("expected bind success, got %+v", r2)
	}
	if got := st.Settings().Notify.QQBot.TargetOpenID; got != "OWNER_OPENID" {
		t.Fatalf("expected TargetOpenID persisted, got %q", got)
	}

	// 3. Stranger sends "额度" -> silently ignored.
	srv.HandleQQBotMessage(context.Background(), qqbot.InboundMessage{
		Scene:   qqbot.SceneC2C,
		OpenID:  "STRANGER_OPENID",
		MsgID:   "m-3",
		Content: "额度",
	})
	select {
	case unexpected := <-replyCh:
		t.Fatalf("stranger should be ignored, got reply %+v", unexpected)
	case <-time.After(60 * time.Millisecond):
	}

	// 4. Bring one collector node online, then owner sends "刷新".
	st.PollCommand("pc-1", "办公电脑", "chrome_extension", "alice@gmail.com", fixedNow)
	srv.HandleQQBotMessage(context.Background(), qqbot.InboundMessage{
		Scene:   qqbot.SceneC2C,
		OpenID:  "OWNER_OPENID",
		MsgID:   "m-4",
		Content: "刷新",
	})
	rAck := <-replyCh
	if rAck.MsgID != "m-4" || rAck.MsgSeq != 1 || !strings.Contains(rAck.Content, "下发实时采集指令") {
		t.Fatalf("expected immediate ack with seq=1, got %+v", rAck)
	}

	// Collector polls command and posts fresh quota report via HTTP.
	cmd := st.PollCommand("pc-1", "办公电脑", "chrome_extension", "alice@gmail.com", fixedNow)
	if cmd == nil {
		t.Fatalf("expected enqueued refresh_now command")
	}
	rem5h := 88
	remW := 70
	vidRem := 920
	vidTot := 1000
	repJSON, _ := json.Marshal(model.ReportRequest{
		NodeID: "pc-1",
		Account: model.ReportAccountInput{
			Email: "alice@gmail.com",
			Label: "主号",
			Tier:  "ai_pro",
		},
		Coding: &model.ReportCodingInput{
			RemainingPct:       &rem5h,
			WeeklyRemainingPct: &remW,
		},
		Video: &model.ReportVideoInput{
			Remaining:    &vidRem,
			MonthlyTotal: &vidTot,
		},
		CommandID: cmd.ID,
	})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/report", bytes.NewReader(repJSON)))
	if rec.Code != http.StatusOK {
		t.Fatalf("report failed: %d %s", rec.Code, rec.Body.String())
	}

	// Passive reply #2 arrives with msg_seq=2 and fresh quota data!
	select {
	case rDone := <-replyCh:
		if rDone.MsgID != "m-4" || rDone.MsgSeq != 2 {
			t.Fatalf("expected follow-up seq=2 for m-4, got %+v", rDone)
		}
		if !strings.Contains(rDone.Content, "实时采集已完成") || !strings.Contains(rDone.Content, "88%") || !strings.Contains(rDone.Content, "70%") {
			t.Fatalf("expected fresh quota summary, got %q", rDone.Content)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for QQ refresh follow-up reply")
	}
}
