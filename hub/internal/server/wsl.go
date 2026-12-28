package server

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

	"gemini-usage-hub/internal/model"
	"gemini-usage-hub/internal/wslagy"
)

// StartWSLCollector runs the background heartbeat + daytime periodic quota refresh loop
// for configured local WSL2 `agy` instances.
func (s *Server) StartWSLCollector(ctx context.Context) {
	if s.WSL == nil {
		return
	}
	s.syncWSLNodesNow()

	// Keep wsl_agy node heartbeats fresh every 60s and run scheduled quota syncs within active hours.
	heartbeatTicker := time.NewTicker(60 * time.Second)
	defer heartbeatTicker.Stop()

	var lastAutoRun time.Time

	// Run an initial warm refresh shortly after boot if WSL collector is enabled with auto-interval.
	select {
	case <-time.After(4 * time.Second):
		cfg := s.Store.Settings().WSL
		s.syncWSLNodesNow()
		if cfg.Enabled && cfg.IntervalMinutes > 0 && len(wslagy.MatchingProfiles(cfg, "all")) > 0 && isWithinWSLActiveWindow(cfg, s.Now()) {
			lastAutoRun = s.Now()
			s.runWSLSweep(ctx, "all", "", "startup")
		}
	case <-ctx.Done():
		return
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeatTicker.C:
			now := s.Now()
			cfg := s.Store.Settings().WSL
			s.Store.SyncWSLNodes(cfg, now)
			if !cfg.Enabled || cfg.IntervalMinutes <= 0 {
				continue
			}
			if len(wslagy.MatchingProfiles(cfg, "all")) == 0 {
				continue
			}
			if !isWithinWSLActiveWindow(cfg, now) {
				continue
			}
			if !lastAutoRun.IsZero() && now.Sub(lastAutoRun) < time.Duration(cfg.IntervalMinutes)*time.Minute {
				continue
			}
			lastAutoRun = now
			go s.runWSLSweep(ctx, "all", "", "scheduled")
		}
	}
}

func (s *Server) syncWSLNodesNow() {
	if s.Store == nil {
		return
	}
	s.Store.SyncWSLNodes(s.Store.Settings().WSL, s.Now())
}

// TriggerWSLRefreshAsync asynchronously refreshes matching WSL profiles (if enabled)
// and returns the count of matched WSL instances that will report back.
func (s *Server) TriggerWSLRefreshAsync(targetNodeID, commandID, reason string) int {
	if s.WSL == nil {
		return 0
	}
	cfg := s.Store.Settings().WSL
	targets := wslagy.MatchingProfiles(cfg, targetNodeID)
	if len(targets) == 0 {
		return 0
	}
	s.Store.SyncWSLNodes(cfg, s.Now())
	go func() {
		timeout := time.Duration(cfg.TimeoutSeconds+15) * time.Second
		if timeout < 45*time.Second {
			timeout = 45 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		s.runWSLSweep(ctx, targetNodeID, commandID, reason)
	}()
	return len(targets)
}

func (s *Server) runWSLSweep(ctx context.Context, targetNodeID, commandID, reason string) []wslagy.ProfileRefreshResult {
	cfg := s.Store.Settings().WSL
	targets := wslagy.MatchingProfiles(cfg, targetNodeID)
	if len(targets) == 0 {
		return nil
	}
	log.Printf("[wsl] sweep start: distro=%s targets=%d cmd=%s reason=%s", cfg.Distro, len(targets), commandID, reason)
	results := s.WSL.RefreshProfiles(ctx, cfg, targetNodeID, commandID)
	for _, res := range results {
		acc, _, err := s.applyReportInternal(res.Report)
		if err != nil {
			log.Printf("[wsl] apply report failed: profile=%s err=%v", res.Profile.ID, err)
			continue
		}
		log.Printf("[wsl] synced: profile=%s email=%s fresh=%v 5h=%d%% week=%d%% dur=%dms msg=%q",
			res.Profile.ID, acc.Email, res.Fresh, acc.Coding.RemainingPct, acc.Coding.WeeklyRemainingPct, res.DurationMs, res.Message)
	}
	return results
}

func (s *Server) handleWSLStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	cfg := s.Store.Settings().WSL
	s.Store.SyncWSLNodes(cfg, s.Now())
	if s.WSL == nil {
		writeJSON(w, r, http.StatusOK, map[string]any{
			"ok":     true,
			"status": wslagy.RuntimeStatus{Enabled: cfg.Enabled, Error: "WSL 采集器未初始化"},
		})
		return
	}
	st := s.WSL.Diagnose(r.Context(), cfg)
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":     true,
		"status": st,
	})
}

func (s *Server) handleWSLRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		TargetNodeID string `json:"targetNodeId"`
	}
	_ = decodeJSON(r.Body, &req)
	if req.TargetNodeID == "" {
		req.TargetNodeID = "all"
	}
	cfg := s.Store.Settings().WSL
	if !cfg.Enabled {
		writeJSON(w, r, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "WSL 采集尚未启用，请先在设置中启用并配置账号实例",
		})
		return
	}
	targets := wslagy.MatchingProfiles(cfg, req.TargetNodeID)
	if len(targets) == 0 {
		writeJSON(w, r, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("未找到匹配的已启用 WSL 实例 (%s)", req.TargetNodeID),
		})
		return
	}
	results := s.runWSLSweep(r.Context(), req.TargetNodeID, "", "wsl_api")
	freshCnt := 0
	for _, item := range results {
		if item.Fresh {
			freshCnt++
		}
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":         true,
		"total":      len(results),
		"freshCount": freshCnt,
		"results":    results,
	})
}

func isWithinWSLActiveWindow(cfg model.WSLSettings, now time.Time) bool {
	start := cfg.ActiveStartHour
	end := cfg.ActiveEndHour
	if start == end {
		return true
	}
	h := now.Local().Hour()
	if start < end {
		return h >= start && h < end
	}
	return h >= start || h < end
}
