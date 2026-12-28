package server

import (
	"bufio"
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
	"gemini-usage-hub/internal/wslagy"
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
		OpenID      string
		MsgType     int
		Content     string
		HasKeyboard bool
		MsgID       string
		MsgSeq      int
	}
	var mu sync.Mutex
	var replies []sentReply
	var menuPutCount int
	replyCh := make(chan sentReply, 10)

	qqAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/getAppAccessToken":
			_, _ = w.Write([]byte(`{"access_token":"chat-tok","expires_in":7200}`))
		case r.URL.Path == "/v2/menu" && r.Method == http.MethodPut:
			mu.Lock()
			menuPutCount++
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case strings.HasPrefix(r.URL.Path, "/v2/users/") && strings.HasSuffix(r.URL.Path, "/messages"):
			openID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v2/users/"), "/messages")
			var body struct {
				MsgType  int    `json:"msg_type"`
				Content  string `json:"content"`
				Markdown *struct {
					Content string `json:"content"`
				} `json:"markdown"`
				Keyboard *qqbot.KeyboardPayload `json:"keyboard"`
				MsgID    string                 `json:"msg_id"`
				MsgSeq   int                    `json:"msg_seq"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			text := body.Content
			if body.MsgType == 2 && body.Markdown != nil {
				text = body.Markdown.Content
			}
			rec := sentReply{
				OpenID:      openID,
				MsgType:     body.MsgType,
				Content:     text,
				HasKeyboard: body.Keyboard != nil,
				MsgID:       body.MsgID,
				MsgSeq:      body.MsgSeq,
			}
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

	// Verify C2C bottom menu sync endpoint.
	menuRec := httptest.NewRecorder()
	srv.ServeHTTP(menuRec, httptest.NewRequest(http.MethodPost, "/api/qqbot/menu", nil))
	if menuRec.Code != http.StatusOK || !strings.Contains(menuRec.Body.String(), `"ok":true`) {
		t.Fatalf("sync menu failed: %d %s", menuRec.Code, menuRec.Body.String())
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

	// 2. Owner sends "绑定" -> atomically persisted as TargetOpenID with rich Markdown card.
	srv.HandleQQBotMessage(context.Background(), qqbot.InboundMessage{
		Scene:   qqbot.SceneC2C,
		OpenID:  "OWNER_OPENID",
		MsgID:   "m-2",
		Content: "绑定",
	})
	r2 := <-replyCh
	if r2.MsgType != 2 || !r2.HasKeyboard || !strings.Contains(r2.Content, "绑定成功") {
		t.Fatalf("expected rich bind success card, got %+v", r2)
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

	// 4. Bring one collector node online via SSE stream and verify "节点" + instant "刷新" wake-up.
	liveSrv := httptest.NewServer(srv)
	defer liveSrv.Close()

	streamCtx, cancelStream := context.WithCancel(context.Background())
	defer cancelStream()
	streamReq, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, liveSrv.URL+"/api/events/stream?nodeId=pc-1&label=PC-主号", nil)
	streamResp, err := http.DefaultClient.Do(streamReq)
	if err != nil {
		t.Fatalf("open sse stream: %v", err)
	}
	defer streamResp.Body.Close()

	sseCmdCh := make(chan model.RemoteCommand, 2)
	sseConnectedCh := make(chan struct{}, 1)
	go func() {
		scanner := bufio.NewScanner(streamResp.Body)
		var curEvent string
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "event:") {
				curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if curEvent == "connected" {
					select {
					case sseConnectedCh <- struct{}{}:
					default:
					}
				} else if curEvent == "command" {
					var cmd model.RemoteCommand
					if json.Unmarshal([]byte(data), &cmd) == nil {
						sseCmdCh <- cmd
					}
				}
			}
		}
	}()

	select {
	case <-sseConnectedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for SSE connected event")
	}

	// Verify "节点" command renders online Chrome node card.
	srv.HandleQQBotMessage(context.Background(), qqbot.InboundMessage{
		Scene:   qqbot.SceneC2C,
		OpenID:  "OWNER_OPENID",
		MsgID:   "m-nodes",
		Content: "节点",
	})
	rNodes := <-replyCh
	if rNodes.MsgType != 2 || !strings.Contains(rNodes.Content, "PC-主号") || !strings.Contains(rNodes.Content, "在线") {
		t.Fatalf("expected nodes card with online PC-主号, got %+v", rNodes)
	}

	// Owner sends "刷新" -> SSE collector receives command immediately (<200ms)!
	srv.HandleQQBotMessage(context.Background(), qqbot.InboundMessage{
		Scene:   qqbot.SceneC2C,
		OpenID:  "OWNER_OPENID",
		MsgID:   "m-4",
		Content: "刷新",
	})
	rAck := <-replyCh
	if rAck.MsgID != "m-4" || rAck.MsgSeq != 1 || !strings.Contains(rAck.Content, "实时唤醒") {
		t.Fatalf("expected instant SSE wake ack with seq=1, got %+v", rAck)
	}

	var pushedCmd model.RemoteCommand
	select {
	case pushedCmd = <-sseCmdCh:
		if pushedCmd.Action != "refresh_now" {
			t.Fatalf("unexpected SSE command: %+v", pushedCmd)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("expected instant SSE command broadcast within 1s")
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
		CommandID: pushedCmd.ID,
	})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/report", bytes.NewReader(repJSON)))
	if rec.Code != http.StatusOK {
		t.Fatalf("report failed: %d %s", rec.Code, rec.Body.String())
	}

	// Passive reply #2 arrives with msg_seq=2 and rich Markdown quota card!
	select {
	case rDone := <-replyCh:
		if rDone.MsgID != "m-4" || rDone.MsgSeq != 2 || rDone.MsgType != 2 {
			t.Fatalf("expected rich follow-up seq=2 for m-4, got %+v", rDone)
		}
		if !strings.Contains(rDone.Content, "实时采集已完成") || !strings.Contains(rDone.Content, "88%") || !strings.Contains(rDone.Content, "70%") {
			t.Fatalf("expected fresh quota markdown card, got %q", rDone.Content)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for QQ refresh follow-up reply")
	}
}

func TestServer_NodeManagementAPI(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.json"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	srv, err := New(st, nil, nil, "tok")
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	now := t0
	srv.Now = func() time.Time { return now }

	_, _, _ = st.ApplyReport(model.ReportRequest{
		NodeID:    "pc_stale",
		NodeLabel: "pc_y90vkt",
		Account:   model.ReportAccountInput{Email: "a@gmail.com"},
	}, t0)
	now = t0.Add(30 * time.Minute)
	_, _, _ = st.ApplyReport(model.ReportRequest{
		NodeID:    "pc_live",
		NodeLabel: "pc_work",
		Account:   model.ReportAccountInput{Email: "a@gmail.com"},
	}, now)

	// 1. Rename live node
	reqRename := httptest.NewRequest(http.MethodPut, "/api/nodes/pc_live", bytes.NewBufferString(`{"label":"主工作机"}`))
	reqRename.Header.Set("X-Hub-Token", "tok")
	recRename := httptest.NewRecorder()
	srv.ServeHTTP(recRename, reqRename)
	if recRename.Code != http.StatusOK || !strings.Contains(recRename.Body.String(), "主工作机") {
		t.Fatalf("rename failed: %d %s", recRename.Code, recRename.Body.String())
	}

	// 2. Prune offline removes pc_stale only
	reqPrune := httptest.NewRequest(http.MethodDelete, "/api/nodes/offline", nil)
	reqPrune.Header.Set("X-Hub-Token", "tok")
	recPrune := httptest.NewRecorder()
	srv.ServeHTTP(recPrune, reqPrune)
	if recPrune.Code != http.StatusOK || !strings.Contains(recPrune.Body.String(), `"pc_stale"`) {
		t.Fatalf("prune offline failed: %d %s", recPrune.Code, recPrune.Body.String())
	}

	// 3. Delete pc_live explicitly
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/nodes/pc_live", nil)
	reqDel.Header.Set("X-Hub-Token", "tok")
	recDel := httptest.NewRecorder()
	srv.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("delete node failed: %d %s", recDel.Code, recDel.Body.String())
	}

	// 4. Deleting missing node returns 404
	rec404 := httptest.NewRecorder()
	req404 := httptest.NewRequest(http.MethodDelete, "/api/nodes/pc_live", nil)
	req404.Header.Set("X-Hub-Token", "tok")
	srv.ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for already-deleted node, got %d", rec404.Code)
	}
}

func TestServer_StaleReportPreservesCacheAndAnnotatesQQCard(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.json"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	srv, err := New(st, nil, nil, "")
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	now := t0
	srv.Now = func() time.Time { return now }

	// 1. Seed fresh quota
	rem5h, remW := 86, 96
	freshTrue := true
	body1, _ := json.Marshal(model.ReportRequest{
		NodeID:  "pc_1",
		Account: model.ReportAccountInput{Email: "alice@gmail.com", Label: "主号", Tier: "ai_pro"},
		Coding: &model.ReportCodingInput{
			RemainingPct:       &rem5h,
			WeeklyRemainingPct: &remW,
			Fresh:              &freshTrue,
			FreshStatus:        "fresh",
			Source:             "antigravity_web",
		},
	})
	rec1 := httptest.NewRecorder()
	srv.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/api/report", bytes.NewReader(body1)))
	if rec1.Code != http.StatusOK {
		t.Fatalf("seed report failed: %d %s", rec1.Code, rec1.Body.String())
	}

	// 2. Subsequent stale capture preserves 86%/96% and flags stale warning
	now = t0.Add(2 * time.Hour)
	freshFalse := false
	body2, _ := json.Marshal(model.ReportRequest{
		NodeID:  "pc_1",
		Account: model.ReportAccountInput{Email: "alice@gmail.com"},
		Coding: &model.ReportCodingInput{
			Fresh:       &freshFalse,
			FreshStatus: "stale_loading_timeout",
			StaleReason: "额度面板 loading 超过 15.0s 未结束，当前页面仅为旧缓存",
			Source:      "antigravity_web",
		},
	})
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/report", bytes.NewReader(body2)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("stale report failed: %d %s", rec2.Code, rec2.Body.String())
	}

	// 3. Snapshot API exposes preserved values + stale metadata
	recSnap := httptest.NewRecorder()
	srv.ServeHTTP(recSnap, httptest.NewRequest(http.MethodGet, "/api/snapshot", nil))
	snapText := recSnap.Body.String()
	if !strings.Contains(snapText, `"stale":true`) || !strings.Contains(snapText, `"hasStaleAccounts":true`) || !strings.Contains(snapText, `"remainingPct":86`) {
		t.Fatalf("expected stale metadata + preserved 86%% in snapshot, got %s", snapText)
	}

	// 4. QQ card preserves old numbers and visibly annotates cache warning
	md, plain := srv.formatQQQuotaCard(now, "实时采集完成（含未更新的历史缓存）")
	for _, want := range []string{"历史缓存", "采集失败", "86%", "96%", "2小时前"} {
		if !strings.Contains(md, want) {
			t.Fatalf("expected QQ markdown to contain %q, got:\n%s", want, md)
		}
		if !strings.Contains(plain, want) {
			t.Fatalf("expected QQ plain text to contain %q, got:\n%s", want, plain)
		}
	}
}

type fakeWSLExec struct {
	mu     sync.Mutex
	calls  [][]string
	handle func(distro string, args []string) wslagy.ExecResult
}

func (f *fakeWSLExec) Run(_ context.Context, distro string, args ...string) wslagy.ExecResult {
	f.mu.Lock()
	cp := append([]string(nil), args...)
	f.calls = append(f.calls, cp)
	f.mu.Unlock()
	return f.handle(distro, args)
}

func TestServer_WSLTriggerAndStatusFlow(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "hub.json"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	srv, err := New(st, nil, nil, "")
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	srv.Now = func() time.Time { return now }

	fake := &fakeWSLExec{
		handle: func(_ string, args []string) wslagy.ExecResult {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "--version") {
				return wslagy.ExecResult{Stdout: "1.6.4"}
			}
			if strings.Contains(joined, "login --status") {
				return wslagy.ExecResult{Stdout: "Signed in as leobert.lan93@gmail.com"}
			}
			return wslagy.ExecResult{
				Stdout: `{"quotas":[{"modelGroup":"Gemini Models","limit":"5h","remainingPercentage":88,"resetTime":"2026-12-28T14:30:00Z"},{"modelGroup":"Gemini Models","limit":"weekly","remainingPercentage":74,"resetTime":"2026-12-31T08:00:00Z"}]}`,
			}
		},
	}
	srv.WSL = wslagy.NewRunner(fake)
	srv.WSL.Now = func() time.Time { return now }

	cfg := st.Settings()
	cfg.WSL.Enabled = true
	cfg.WSL.Distro = "GeminiAgyWSL"
	cfg.WSL.Profiles = []model.WSLProfile{
		{ID: "leo", Email: "leobert.lan93@gmail.com", Label: "leo", Tier: "ai_pro", Enabled: true},
	}
	if err := st.UpdateSettings(cfg, now); err != nil {
		t.Fatalf("update settings: %v", err)
	}

	// 1. Diagnose API checks distro, version, and profile auth
	recStat := httptest.NewRecorder()
	srv.ServeHTTP(recStat, httptest.NewRequest(http.MethodGet, "/api/wsl/status", nil))
	if recStat.Code != http.StatusOK || !strings.Contains(recStat.Body.String(), `"agyVersion":"1.6.4"`) || !strings.Contains(recStat.Body.String(), `"authenticated":true`) {
		t.Fatalf("unexpected wsl status: %d %s", recStat.Code, recStat.Body.String())
	}

	// 2. Direct synchronous WSL refresh updates store deterministically
	recRef := httptest.NewRecorder()
	srv.ServeHTTP(recRef, httptest.NewRequest(http.MethodPost, "/api/wsl/refresh", bytes.NewBufferString(`{"targetNodeId":"all"}`)))
	if recRef.Code != http.StatusOK || !strings.Contains(recRef.Body.String(), `"freshCount":1`) {
		t.Fatalf("unexpected wsl refresh: %d %s", recRef.Code, recRef.Body.String())
	}

	snap, nodes := st.Snapshot(now)
	if len(snap.Accounts) != 1 || snap.Accounts[0].Coding.RemainingPct != 88 || snap.Accounts[0].Coding.WeeklyRemainingPct != 74 || snap.Accounts[0].Coding.Source != "agy_cli" {
		t.Fatalf("unexpected account after wsl refresh: %+v", snap.Accounts)
	}
	if len(nodes) != 1 || nodes[0].NodeID != "wsl_leo" || nodes[0].CollectorType != "wsl_agy" || !nodes[0].Online {
		t.Fatalf("unexpected wsl node after refresh: %+v", nodes)
	}
}
