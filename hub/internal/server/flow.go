package server

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

	"gemini-usage-hub/internal/flowcdp"
	"gemini-usage-hub/internal/model"
)

// StartFlowCollector runs the low-frequency daytime background loop for managed headless
// Chrome CDP Google Flow video credit collection (zero persistent browser processes).
func (s *Server) StartFlowCollector(ctx context.Context) {
	if s.Flow == nil {
		return
	}
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()

	var lastAutoRun time.Time

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := s.Now()
			settings := s.Store.Settings()
			cfg := settings.Flow
			if !cfg.Enabled || cfg.IntervalHours <= 0 {
				continue
			}
			if len(settings.WSL.Profiles) == 0 {
				continue
			}
			if !isWithinFlowActiveWindow(cfg, now) {
				continue
			}
			if !lastAutoRun.IsZero() && now.Sub(lastAutoRun) < time.Duration(cfg.IntervalHours)*time.Hour {
				continue
			}
			lastAutoRun = now
			go s.runFlowSweep(ctx, "all", "scheduled")
		}
	}
}

// TriggerFlowRefreshAsync launches a non-blocking background Flow CDP refresh for initialized profiles.
func (s *Server) TriggerFlowRefreshAsync(targetID, reason string) int {
	if s.Flow == nil {
		return 0
	}
	settings := s.Store.Settings()
	if !settings.Flow.Enabled || len(settings.WSL.Profiles) == 0 {
		return 0
	}
	diag := s.Flow.Diagnose(settings.Flow, settings.WSL.Profiles)
	if !diag.ChromeReady {
		return 0
	}
	readyProfiles := make([]model.WSLProfile, 0, len(settings.WSL.Profiles))
	readyMap := make(map[string]bool, len(diag.Profiles))
	for _, dp := range diag.Profiles {
		if dp.HasProfile {
			readyMap[dp.ID] = true
		}
	}
	for _, p := range settings.WSL.Profiles {
		if p.Enabled && readyMap[p.ID] {
			readyProfiles = append(readyProfiles, p)
		}
	}
	if len(readyProfiles) == 0 {
		return 0
	}

	go func() {
		timeout := time.Duration(settings.Flow.TimeoutSeconds*2+20) * time.Second
		if timeout < 60*time.Second {
			timeout = 60 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		s.runFlowSweepWithProfiles(ctx, settings.Flow, readyProfiles, targetID, reason)
	}()
	return len(readyProfiles)
}

func (s *Server) runFlowSweep(ctx context.Context, targetID, reason string) []flowcdp.ProfileRefreshResult {
	settings := s.Store.Settings()
	return s.runFlowSweepWithProfiles(ctx, settings.Flow, settings.WSL.Profiles, targetID, reason)
}

func (s *Server) runFlowSweepWithProfiles(ctx context.Context, cfg model.FlowSettings, profiles []model.WSLProfile, targetID, reason string) []flowcdp.ProfileRefreshResult {
	if s.Flow == nil || !cfg.Enabled || len(profiles) == 0 {
		return nil
	}
	log.Printf("[flow] sweep start: target=%s profiles=%d reason=%s", targetID, len(profiles), reason)
	results := s.Flow.RefreshProfiles(ctx, cfg, profiles, targetID)
	for _, res := range results {
		if !res.OK {
			log.Printf("[flow] profile=%s skipped/failed (%dms): %s", res.Profile.ID, res.DurationMs, res.Message)
			continue
		}
		acc, _, err := s.applyReportInternal(res.Report)
		if err != nil {
			log.Printf("[flow] apply report failed: profile=%s err=%v", res.Profile.ID, err)
			continue
		}
		log.Printf("[flow] synced: profile=%s email=%s credits=%d reset=%s dur=%dms",
			res.Profile.ID, acc.Email, acc.Video.Remaining, acc.Video.ResetDate, res.DurationMs)
	}
	return results
}

func (s *Server) handleFlowStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	settings := s.Store.Settings()
	if s.Flow == nil {
		writeJSON(w, r, http.StatusOK, map[string]any{
			"ok":     true,
			"status": flowcdp.RuntimeStatus{Enabled: settings.Flow.Enabled, Error: "Flow 采集器未初始化"},
		})
		return
	}
	st := s.Flow.Diagnose(settings.Flow, settings.WSL.Profiles)
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":     true,
		"status": st,
	})
}

func (s *Server) handleFlowRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		TargetID string `json:"targetId"`
	}
	_ = decodeJSON(r.Body, &req)
	if req.TargetID == "" {
		req.TargetID = "all"
	}
	settings := s.Store.Settings()
	if !settings.Flow.Enabled {
		writeJSON(w, r, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "Flow CDP 采集尚未启用，请先在设置中勾选启用",
		})
		return
	}
	if len(settings.WSL.Profiles) == 0 {
		writeJSON(w, r, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "尚未配置任何账号实例",
		})
		return
	}
	results := s.runFlowSweep(r.Context(), req.TargetID, "flow_api")
	if len(results) == 0 {
		writeJSON(w, r, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("未找到匹配的账号实例 (%s)", req.TargetID),
		})
		return
	}
	okCnt := 0
	for _, item := range results {
		if item.OK {
			okCnt++
		}
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":      true,
		"total":   len(results),
		"okCount": okCnt,
		"results": results,
	})
}

func isWithinFlowActiveWindow(cfg model.FlowSettings, now time.Time) bool {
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
