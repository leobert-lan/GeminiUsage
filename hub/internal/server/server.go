// Package server exposes the lightweight, Tailscale-friendly HTTP API and
// embedded cacheable Web UI for the Jetson Orin Nano Hub.
//
// 带宽与缓存优化（适配 20~200 KB/s Tailscale DERP 中继）：
//   - 所有静态资源通过 go:embed 打包进单文件二进制，带内容 SHA-256 ETag + Cache-Control + gzip。
//   - /api/snapshot 支持基于 Store Revision 与分钟粒度的 ETag / 304 Not Modified + gzip。
package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"gemini-usage-hub/internal/advisor"
	"gemini-usage-hub/internal/model"
	"gemini-usage-hub/internal/notify"
	"gemini-usage-hub/internal/qqbot"
	"gemini-usage-hub/internal/sentinel"
	"gemini-usage-hub/internal/store"
	"gemini-usage-hub/internal/wslagy"
)

//go:embed web/*
var webFS embed.FS

type cachedAsset struct {
	raw         []byte
	gzipped     []byte
	etag        string
	contentType string
}

type Server struct {
	Store            *store.Store
	Notifier         *notify.Dispatcher
	Sentinel         *sentinel.Sentinel
	QQBot            *qqbot.Runner
	WSL              *wslagy.Runner
	Token            string // Optional shared secret (X-Hub-Token)
	Now              func() time.Time
	QQRefreshTimeout time.Duration
	QQRefreshSettle  time.Duration
	SSEPingInterval  time.Duration

	broker    *commandBroker
	qqWaitMu  sync.Mutex
	qqWaiters map[string]*qqRefreshWaiter

	assets map[string]cachedAsset
	mux    *http.ServeMux
}

func New(st *store.Store, notifier *notify.Dispatcher, sent *sentinel.Sentinel, token string) (*Server, error) {
	if notifier == nil {
		notifier = notify.New()
	}
	if sent == nil {
		sent = sentinel.New()
	}
	srv := &Server{
		Store:            st,
		Notifier:         notifier,
		Sentinel:         sent,
		WSL:              wslagy.NewRunner(nil),
		Token:            strings.TrimSpace(token),
		Now:              time.Now,
		QQRefreshTimeout: 150 * time.Second,
		QQRefreshSettle:  5 * time.Second,
		SSEPingInterval:  20 * time.Second,
		broker:           newCommandBroker(),
		qqWaiters:        make(map[string]*qqRefreshWaiter),
		assets:           make(map[string]cachedAsset),
		mux:              http.NewServeMux(),
	}
	srv.QQBot = qqbot.NewRunner(notifier.QQBot, srv.qqBotGatewayConfig, srv.HandleQQBotMessage)

	if err := srv.loadEmbeddedAssets(); err != nil {
		return nil, err
	}
	srv.registerRoutes()
	return srv, nil
}

func (s *Server) loadEmbeddedAssets() error {
	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		return err
	}
	return fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		raw, err := fs.ReadFile(sub, p)
		if err != nil {
			return err
		}
		var gzBuf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression)
		_, _ = zw.Write(raw)
		_ = zw.Close()

		sum := sha256.Sum256(raw)
		etag := `"` + hex.EncodeToString(sum[:8]) + `"`

		ct := "application/octet-stream"
		switch path.Ext(p) {
		case ".html":
			ct = "text/html; charset=utf-8"
		case ".css":
			ct = "text/css; charset=utf-8"
		case ".js":
			ct = "application/javascript; charset=utf-8"
		case ".json":
			ct = "application/json; charset=utf-8"
		}

		s.assets["/"+p] = cachedAsset{
			raw:         raw,
			gzipped:     gzBuf.Bytes(),
			etag:        etag,
			contentType: ct,
		}
		return nil
	})
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("/health", s.handleHealth)
	s.mux.HandleFunc("/api/snapshot", s.withAuth(s.handleSnapshot))
	s.mux.HandleFunc("/api/report", s.withAuth(s.handleReport))
	s.mux.HandleFunc("/api/commands/trigger", s.withAuth(s.handleTriggerCommand))
	s.mux.HandleFunc("/api/commands/poll", s.withAuth(s.handlePollCommand))
	s.mux.HandleFunc("/api/commands/ack", s.withAuth(s.handleAckCommand))
	s.mux.HandleFunc("/api/events/stream", s.withAuth(s.handleEventStream))
	s.mux.HandleFunc("/api/accounts", s.withAuth(s.handleAccounts))
	s.mux.HandleFunc("/api/accounts/", s.withAuth(s.handleAccountByID))
	s.mux.HandleFunc("/api/nodes/offline", s.withAuth(s.handlePruneOfflineNodes))
	s.mux.HandleFunc("/api/nodes/", s.withAuth(s.handleNodeByID))
	s.mux.HandleFunc("/api/settings", s.withAuth(s.handleSettings))
	s.mux.HandleFunc("/api/notify/test", s.withAuth(s.handleNotifyTest))
	s.mux.HandleFunc("/api/qqbot/menu", s.withAuth(s.handleQQBotSyncMenu))
	s.mux.HandleFunc("/api/sentinel/check", s.withAuth(s.handleSentinelCheck))
	s.mux.HandleFunc("/api/wsl/status", s.withAuth(s.handleWSLStatus))
	s.mux.HandleFunc("/api/wsl/refresh", s.withAuth(s.handleWSLRefresh))
	s.mux.HandleFunc("/", s.handleStatic)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// CORS for Chrome/Edge extension background workers & mobile browsers
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Hub-Token, If-None-Match")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Token != "" {
			provided := strings.TrimSpace(r.Header.Get("X-Hub-Token"))
			if provided == "" {
				provided = strings.TrimSpace(r.URL.Query().Get("token"))
			}
			if subtle.ConstantTimeCompare([]byte(provided), []byte(s.Token)) != 1 {
				writeJSON(w, r, http.StatusUnauthorized, map[string]any{
					"ok":    false,
					"error": "unauthorized: missing or invalid X-Hub-Token",
				})
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	key := r.URL.Path
	if key == "/" || key == "" {
		key = "/index.html"
	}
	asset, ok := s.assets[key]
	if !ok {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", asset.contentType)
	w.Header().Set("ETag", asset.etag)
	w.Header().Set("Cache-Control", "public, max-age=3600, must-revalidate")
	w.Header().Set("Vary", "Accept-Encoding")

	if r.Header.Get("If-None-Match") == asset.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(asset.gzipped)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(asset.gzipped)
		}
		return
	}

	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(asset.raw)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(asset.raw)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":       true,
		"revision": s.Store.Revision(),
		"authReq":  s.Token != "",
		"time":     s.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	now := s.Now()
	s.syncWSLNodesNow()
	data, nodes := s.Store.Snapshot(now)

	// ETag couples revision + current minute so unchanged polls hit 304 Not Modified.
	etag := fmt.Sprintf(`W/"rev-%d-m%d-n%d"`, data.Revision, now.Unix()/60, countOnline(nodes))
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	holidayAlert := ""
	if data.Settings.Sentinel.Enabled {
		holidayAlert = data.Sentinel.HolidayAlert
		if holidayAlert == "" {
			holidayAlert = sentinel.ComputeHolidayAlert(now)
		}
	}
	plan := advisor.BuildPlan(data.Accounts, now, data.Settings, holidayAlert)

	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":        true,
		"revision":  data.Revision,
		"updatedAt": data.UpdatedAt,
		"serverNow": now.UTC().Format(time.RFC3339),
		"plan":      plan,
		"nodes":     nodes,
		"sentinel":  data.Sentinel,
		"commands":  trimCommands(data.Commands, 5),
	})
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req model.ReportRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	acc, isNew, err := s.applyReportInternal(req)
	if err != nil {
		writeJSON(w, r, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":       true,
		"isNew":    isNew,
		"account":  acc,
		"revision": s.Store.Revision(),
	})
}

// applyReportInternal merges a report from either an HTTP collector (Chrome Extension)
// or the in-process WSL agy runner through the single authoritative Store + QQ waiter pipeline.
func (s *Server) applyReportInternal(req model.ReportRequest) (model.Account, bool, error) {
	now := s.Now()
	acc, isNew, err := s.Store.ApplyReport(req, now)
	if err != nil {
		return model.Account{}, false, err
	}
	log.Printf("[hub] report: node=%s type=%s email=%s cmd=%s 5h=%d%% week=%d%% video=%d stale=%v reason=%q",
		req.NodeID, req.CollectorType, acc.Email, req.CommandID, acc.Coding.RemainingPct, acc.Coding.WeeklyRemainingPct, acc.Video.Remaining, acc.Coding.Stale, acc.Coding.StaleReason)

	// Wake any pending QQ "刷新" session waiting for this commandID.
	handledByQQ := s.notifyQQRefreshReport(req.CommandID, req.NodeID, acc.Coding.Stale)

	// Optional push notification when a remote-triggered capture finishes
	cfg := s.Store.Settings().Notify
	if req.CommandID != "" && cfg.NotifyOnRemoteDone {
		if handledByQQ {
			// Avoid duplicate QQ push when the QQ refresh waiter will deliver the full summary.
			cfg.QQBot.Enabled = false
		}
		go func(account model.Account, ncfg model.NotifySettings) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			title := "远程额度上报完成"
			c5h := "未采集"
			if account.Coding.RemainingPct >= 0 {
				c5h = fmt.Sprintf("%d%%", account.Coding.RemainingPct)
			}
			cw := "未采集"
			if account.Coding.WeeklyRemainingPct >= 0 {
				cw = fmt.Sprintf("%d%%", account.Coding.WeeklyRemainingPct)
			}
			vid := "未采集"
			if account.Video.Remaining >= 0 {
				vid = fmt.Sprintf("%d", account.Video.Remaining)
			}
			body := fmt.Sprintf("账号「%s」：5H %s / 周池 %s，AI 积分 %s", account.Label, c5h, cw, vid)
			if account.Coding.Stale {
				title = "远程采集未拿到最新额度（保留历史缓存）"
				body = fmt.Sprintf("账号「%s」采集失败（%s），保留历史缓存：5H %s / 周池 %s，AI 积分 %s",
					account.Label, account.Coding.StaleReason, c5h, cw, vid)
			}
			s.Notifier.SendAll(ctx, ncfg, title, body)
		}(acc, cfg)
	}
	return acc, isNew, nil
}

func (s *Server) handleTriggerCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		TargetNodeID string `json:"targetNodeId"`
		Action       string `json:"action"`
		Reason       string `json:"reason"`
	}
	_ = decodeJSON(r.Body, &req)

	cmd, err := s.Store.EnqueueCommand(req.TargetNodeID, req.Action, req.Reason, s.Now())
	if err != nil {
		writeJSON(w, r, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	wslTriggered := s.TriggerWSLRefreshAsync(cmd.TargetNodeID, cmd.ID, cmd.Reason)
	pushed := s.BroadcastCommand(cmd)
	log.Printf("[hub] trigger: cmd=%s target=%s action=%s reason=%s wslTriggered=%d sseWoken=%d", cmd.ID, cmd.TargetNodeID, cmd.Action, cmd.Reason, wslTriggered, pushed)
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":           true,
		"command":      cmd,
		"wslTriggered": wslTriggered,
		"sseWoken":     pushed,
	})
}

func (s *Server) handlePollCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	nodeID := strings.TrimSpace(q.Get("nodeId"))
	if nodeID == "" {
		writeJSON(w, r, http.StatusBadRequest, map[string]any{"ok": false, "error": "nodeId is required"})
		return
	}
	cmd := s.Store.PollCommand(
		nodeID,
		strings.TrimSpace(q.Get("label")),
		strings.TrimSpace(q.Get("collectorType")),
		strings.TrimSpace(q.Get("email")),
		s.Now(),
	)
	if cmd != nil {
		log.Printf("[hub] poll dispatch: node=%s -> cmd=%s (%s)", nodeID, cmd.ID, cmd.Reason)
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":      true,
		"command": cmd,
	})
}

func (s *Server) handleAckCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		CommandID string `json:"commandId"`
		NodeID    string `json:"nodeId"`
		Status    string `json:"status"`
		Message   string `json:"message"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := s.Store.AckCommand(req.CommandID, req.NodeID, req.Status, req.Message, s.Now()); err != nil {
		writeJSON(w, r, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	log.Printf("[hub] ack: cmd=%s node=%s status=%s msg=%s", req.CommandID, req.NodeID, req.Status, req.Message)
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var acc model.Account
	if err := decodeJSON(r.Body, &acc); err != nil {
		writeJSON(w, r, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	saved, err := s.Store.UpsertAccount(acc, s.Now())
	if err != nil {
		writeJSON(w, r, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "account": saved})
}

func (s *Server) handleAccountByID(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/accounts/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	id := parts[0]

	if len(parts) == 2 && parts[1] == "quick" && r.Method == http.MethodPost {
		var req struct {
			Action string `json:"action"`
		}
		if err := decodeJSON(r.Body, &req); err != nil {
			writeJSON(w, r, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		acc, err := s.Store.QuickAccountAction(id, req.Action, s.Now())
		if err != nil {
			writeJSON(w, r, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if acc == nil {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "account": acc})
		return
	}

	if len(parts) == 1 && r.Method == http.MethodDelete {
		ok, err := s.Store.DeleteAccount(id, s.Now())
		if err != nil {
			writeJSON(w, r, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
		return
	}

	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func (s *Server) handlePruneOfflineNodes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	deleted, err := s.Store.PruneOfflineNodes(s.Now())
	if err != nil {
		writeJSON(w, r, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	log.Printf("[hub] prune offline nodes: deleted=%v", deleted)
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":      true,
		"deleted": deleted,
		"count":   len(deleted),
	})
}

func (s *Server) handleNodeByID(w http.ResponseWriter, r *http.Request) {
	rawID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/nodes/"), "/")
	if rawID == "" || strings.Contains(rawID, "/") {
		http.NotFound(w, r)
		return
	}
	nodeID, err := url.PathUnescape(rawID)
	if err != nil || strings.TrimSpace(nodeID) == "" {
		writeJSON(w, r, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid nodeId"})
		return
	}

	switch r.Method {
	case http.MethodDelete:
		ok, err := s.Store.DeleteNode(nodeID, s.Now())
		if err != nil {
			writeJSON(w, r, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		log.Printf("[hub] node deleted: id=%s", nodeID)
		writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "nodeId": nodeID})

	case http.MethodPut, http.MethodPatch:
		var req struct {
			Label string `json:"label"`
		}
		if err := decodeJSON(r.Body, &req); err != nil {
			writeJSON(w, r, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		node, err := s.Store.RenameNode(nodeID, req.Label, s.Now())
		if err != nil {
			writeJSON(w, r, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if node == nil {
			http.NotFound(w, r)
			return
		}
		log.Printf("[hub] node renamed: id=%s label=%q pinned=%v", nodeID, node.Label, node.LabelPinned)
		writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "node": node})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, r, http.StatusOK, map[string]any{
			"ok":          true,
			"settings":    s.Store.Settings(),
			"qqbotStatus": s.QQBotStatus(),
		})
	case http.MethodPut, http.MethodPost:
		var next model.Settings
		if err := decodeJSON(r.Body, &next); err != nil {
			writeJSON(w, r, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if err := s.Store.UpdateSettings(next, s.Now()); err != nil {
			writeJSON(w, r, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		s.syncWSLNodesNow()
		s.ReloadQQBot()
		writeJSON(w, r, http.StatusOK, map[string]any{
			"ok":          true,
			"settings":    s.Store.Settings(),
			"qqbotStatus": s.QQBotStatus(),
		})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleNotifyTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	cfg := s.Store.Settings().Notify
	results := s.Notifier.SendAll(
		r.Context(),
		cfg,
		"GeminiUsage 测试推送",
		fmt.Sprintf("来自本机总端的连通性测试（%s）", s.Now().Format("15:04:05")),
	)
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":      true,
		"results": results,
	})
}

func (s *Server) handleQQBotSyncMenu(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	err := s.SyncQQBotMenu(r.Context())
	if err != nil {
		writeJSON(w, r, http.StatusOK, map[string]any{
			"ok":          false,
			"error":       err.Error(),
			"qqbotStatus": s.QQBotStatus(),
		})
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":          true,
		"qqbotStatus": s.QQBotStatus(),
	})
}

func (s *Server) handleSentinelCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	fresh, status, err := s.RunSentinelOnce(r.Context())
	if err != nil {
		writeJSON(w, r, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":     true,
		"status": status,
		"fresh":  fresh,
	})
}

// RunSentinelOnce checks configured RSS/Atom feeds, saves new reset events, and notifies enabled channels.
func (s *Server) RunSentinelOnce(ctx context.Context) ([]model.ResetEvent, string, error) {
	now := s.Now()
	cfg := s.Store.Settings()
	holiday := sentinel.ComputeHolidayAlert(now)

	events, status := s.Sentinel.CheckFeeds(ctx, cfg.Sentinel.FeedURLs, now)
	fresh, err := s.Store.RecordSentinelCheck(status, holiday, events, now)
	if err != nil {
		return nil, status, err
	}

	if len(fresh) > 0 && cfg.Notify.NotifyOnReset {
		top := fresh[0]
		body := fmt.Sprintf("检测到疑似全员重置信号：%s\n%s", top.Title, top.Link)
		s.Notifier.SendAll(ctx, cfg.Notify, "Antigravity 额度重置提醒", body)
	}
	return fresh, status, nil
}

func decodeJSON(body io.Reader, dst any) error {
	dec := json.NewDecoder(io.LimitReader(body, 1<<20))
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, r *http.Request, code int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "json encode error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Vary", "Accept-Encoding")

	if len(raw) > 256 && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		_, _ = zw.Write(raw)
		_ = zw.Close()
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(code)
		_, _ = w.Write(buf.Bytes())
		return
	}

	w.WriteHeader(code)
	_, _ = w.Write(raw)
}

func countOnline(nodes []model.CollectorNode) int {
	c := 0
	for _, n := range nodes {
		if n.Online {
			c++
		}
	}
	return c
}

func trimCommands(cmds []model.RemoteCommand, max int) []model.RemoteCommand {
	if len(cmds) <= max {
		return cmds
	}
	return cmds[:max]
}
