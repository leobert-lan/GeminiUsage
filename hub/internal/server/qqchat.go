package server

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"gemini-usage-hub/internal/advisor"
	"gemini-usage-hub/internal/model"
	"gemini-usage-hub/internal/qqbot"
	"gemini-usage-hub/internal/sentinel"
)

type qqRefreshWaiter struct {
	commandID     string
	scene         string
	openID        string
	msgID         string
	nextSeq       int
	expectedNodes int
	reportedNodes map[string]bool
	reportCh      chan struct{}
}

func (s *Server) qqBotGatewayConfig() qqbot.GatewayConfig {
	cfg := s.Store.Settings().Notify.QQBot
	return qqbot.GatewayConfig{
		Enabled:      cfg.Enabled,
		AppID:        cfg.AppID,
		AppSecret:    cfg.AppSecret,
		APIBaseURL:   cfg.APIBaseURL,
		TargetType:   cfg.TargetType,
		TargetOpenID: cfg.TargetOpenID,
	}
}

// StartQQBot runs the outbound official QQ Bot WebSocket supervisor until ctx is canceled.
func (s *Server) StartQQBot(ctx context.Context) {
	if s.QQBot != nil {
		s.QQBot.Run(ctx)
	}
}

// ReloadQQBot notifies the WebSocket supervisor to immediately apply updated settings.
func (s *Server) ReloadQQBot() {
	if s.QQBot != nil {
		s.QQBot.Reload()
	}
}

// QQBotStatus returns the live runtime status of the official QQ Bot WebSocket link.
func (s *Server) QQBotStatus() qqbot.RuntimeStatus {
	if s.QQBot == nil {
		return qqbot.RuntimeStatus{State: "disabled"}
	}
	return s.QQBot.Status()
}

// HandleQQBotMessage processes inbound C2C / Group @mention events from Tencent's gateway.
func (s *Server) HandleQQBotMessage(ctx context.Context, msg qqbot.InboundMessage) {
	cfg := s.Store.Settings().Notify.QQBot
	if !cfg.Enabled || strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.AppSecret) == "" {
		return
	}

	cmdText := normalizeQQCommand(msg.Content)
	boundOpenID := strings.TrimSpace(cfg.TargetOpenID)
	boundScene := qqbot.NormalizeScene(cfg.TargetType)
	log.Printf("[qqbot] inbound: scene=%s openid=%s cmd=%q bound=%v", msg.Scene, shortOpenID(msg.OpenID), cmdText, boundOpenID != "")

	// 1. First-time owner binding flow when TargetOpenID is not yet set.
	if boundOpenID == "" {
		if isBindCommand(cmdText) {
			bound, err := s.Store.BindQQBotTarget(msg.Scene, msg.OpenID, s.Now())
			if err != nil {
				log.Printf("[qqbot] bind target failed: %v", err)
				s.replyQQ(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1, "绑定失败：保存总端配置出错，请查看总端日志。")
				return
			}
			if bound {
				s.replyQQ(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1,
					"绑定成功！已将当前会话设为 GeminiUsage 专属通道。\n发送「额度」查看当前快照，发送「刷新」唤醒电脑实时采集，发送「帮助」查看指令。")
				return
			}
			// Another message won the race; re-check ownership below.
			cfg = s.Store.Settings().Notify.QQBot
			boundOpenID = strings.TrimSpace(cfg.TargetOpenID)
			boundScene = qqbot.NormalizeScene(cfg.TargetType)
		} else {
			s.replyQQ(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1,
				"尚未绑定主人会话。请发送「绑定」将当前会话设为 GeminiUsage 专属通道（也可在总端设置页填入 OpenID）。")
			return
		}
	}

	// 2. Strict whitelist check once bound: silently ignore unauthorized users/groups.
	if boundOpenID != msg.OpenID || boundScene != msg.Scene {
		return
	}

	// 3. Authorized ChatOps command dispatch.
	switch {
	case isBindCommand(cmdText):
		s.replyQQ(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1,
			"当前会话已完成绑定。\n发送「额度」查余额，发送「刷新」唤醒电脑实时采集，发送「帮助」查看指令。")

	case isHelpCommand(cmdText):
		s.replyQQ(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1,
			"GeminiUsage 指令列表：\n· 额度 — 查看当前最优账号与双额度快照\n· 刷新 — 唤醒在线电脑实时采集并回传\n· 帮助 — 查看本指令说明")

	case isRefreshCommand(cmdText):
		s.handleQQRefreshCommand(ctx, cfg, msg)

	case isQuotaCommand(cmdText) || cmdText == "":
		summary := s.formatQQQuotaSummary(s.Now())
		s.replyQQ(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1, summary)

	default:
		s.replyQQ(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1,
			"未识别指令。可发送「额度」「刷新」或「帮助」。")
	}
}

func (s *Server) handleQQRefreshCommand(ctx context.Context, cfg model.QQBotConfig, msg qqbot.InboundMessage) {
	now := s.Now()
	_, nodes := s.Store.Snapshot(now)
	online := countOnline(nodes)
	if online == 0 {
		body := s.formatQQQuotaSummary(now) + "\n\n提示：当前无在线采集节点，以上为最近缓存快照。"
		s.replyQQ(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1, body)
		return
	}

	cmd, err := s.Store.EnqueueCommand("all", "refresh_now", "qq_bot", now)
	if err != nil {
		s.replyQQ(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1, "下发采集指令失败，请稍后重试。")
		return
	}

	s.registerQQRefreshWaiter(cmd.ID, msg, online)
	log.Printf("[qqbot] refresh queued: cmd=%s expectedNodes=%d", cmd.ID, online)
	s.replyQQ(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1,
		fmt.Sprintf("已向 %d 个在线节点下发实时采集指令，等待电脑回报中（约 1–2 分钟内返回最新结果）...", online))
}

func (s *Server) registerQQRefreshWaiter(commandID string, msg qqbot.InboundMessage, expectedNodes int) {
	w := &qqRefreshWaiter{
		commandID:     commandID,
		scene:         msg.Scene,
		openID:        msg.OpenID,
		msgID:         msg.MsgID,
		nextSeq:       2, // Passive reply #1 was the immediate ack; follow-up uses seq=2.
		expectedNodes: expectedNodes,
		reportedNodes: make(map[string]bool),
		reportCh:      make(chan struct{}, 1),
	}

	s.qqWaitMu.Lock()
	s.qqWaiters[commandID] = w
	s.qqWaitMu.Unlock()

	maxWait := s.QQRefreshTimeout
	if maxWait <= 0 {
		maxWait = 150 * time.Second
	}
	settleWait := s.QQRefreshSettle
	if settleWait <= 0 {
		settleWait = 5 * time.Second
	}

	go func() {
		defer func() {
			s.qqWaitMu.Lock()
			delete(s.qqWaiters, commandID)
			s.qqWaitMu.Unlock()
		}()

		maxTimer := time.NewTimer(maxWait)
		defer maxTimer.Stop()

		var settleTimer *time.Timer
		var settleCh <-chan time.Time
		defer func() {
			if settleTimer != nil {
				settleTimer.Stop()
			}
		}()

		timedOut := false
		for {
			select {
			case <-w.reportCh:
				s.qqWaitMu.Lock()
				got := len(w.reportedNodes)
				s.qqWaitMu.Unlock()
				if got >= w.expectedNodes {
					goto finish
				}
				if settleTimer == nil {
					settleTimer = time.NewTimer(settleWait)
					settleCh = settleTimer.C
				} else {
					settleTimer.Reset(settleWait)
				}
			case <-settleCh:
				goto finish
			case <-maxTimer.C:
				timedOut = true
				goto finish
			}
		}

	finish:
		s.qqWaitMu.Lock()
		reportedCount := len(w.reportedNodes)
		s.qqWaitMu.Unlock()
		log.Printf("[qqbot] refresh finish: cmd=%s reported=%d/%d timedOut=%v", commandID, reportedCount, w.expectedNodes, timedOut)

		cfg := s.Store.Settings().Notify.QQBot
		if !cfg.Enabled || strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.AppSecret) == "" {
			return
		}

		prefix := "实时采集已完成：\n"
		if timedOut && reportedCount == 0 {
			prefix = "等待电脑节点回报超时，返回当前缓存快照：\n"
		}
		replyCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		s.replyQQ(replyCtx, cfg, w.scene, w.openID, w.msgID, w.nextSeq, prefix+s.formatQQQuotaSummary(s.Now()))
	}()
}

// notifyQQRefreshReport wakes a pending QQ "刷新" session when a collector reports back.
// Returns true if a QQ refresh waiter owns this commandID.
func (s *Server) notifyQQRefreshReport(commandID, nodeID string) bool {
	if commandID == "" {
		return false
	}
	s.qqWaitMu.Lock()
	w, ok := s.qqWaiters[commandID]
	if ok {
		if nodeID == "" {
			nodeID = "unknown"
		}
		w.reportedNodes[nodeID] = true
		log.Printf("[qqbot] refresh wake: cmd=%s node=%s reported=%d/%d", commandID, nodeID, len(w.reportedNodes), w.expectedNodes)
		select {
		case w.reportCh <- struct{}{}:
		default:
		}
	}
	s.qqWaitMu.Unlock()
	return ok
}

func (s *Server) replyQQ(ctx context.Context, cfg model.QQBotConfig, scene, openID, msgID string, msgSeq int, text string) {
	if s.Notifier == nil || s.Notifier.QQBot == nil {
		return
	}
	replyCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	_, err := s.Notifier.QQBot.SendText(replyCtx, qqbot.MessageOptions{
		APIBaseURL: cfg.APIBaseURL,
		AppID:      cfg.AppID,
		AppSecret:  cfg.AppSecret,
		Scene:      scene,
		OpenID:     openID,
		Content:    qqbot.SanitizeActiveText(text),
		MsgID:      msgID,
		MsgSeq:     msgSeq,
	})
	if err != nil {
		log.Printf("[qqbot] reply failed (scene=%s, seq=%d): %v", scene, msgSeq, err)
	}
}

func (s *Server) formatQQQuotaSummary(now time.Time) string {
	data, nodes := s.Store.Snapshot(now)
	holidayAlert := ""
	if data.Settings.Sentinel.Enabled {
		holidayAlert = data.Sentinel.HolidayAlert
		if holidayAlert == "" {
			holidayAlert = sentinel.ComputeHolidayAlert(now)
		}
	}
	plan := advisor.BuildPlan(data.Accounts, now, data.Settings, holidayAlert)

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("GeminiUsage 额度快照 (%s)\n", now.Local().Format("15:04")))

	if bc := plan.CodingPlan.Recommended; bc != nil {
		sb.WriteString(fmt.Sprintf("编程首选：%s（5H %s / 周池 %s）\n",
			bc.Account.Label,
			formatPct(bc.Coding.RemainingPct),
			formatPct(bc.Coding.WeeklyRemainingPct),
		))
	} else if nr := plan.CodingPlan.NextRecovery; nr != nil {
		wait := nr.Coding.CooldownText
		if nr.Coding.WeeklyRemainingPct == 0 && nr.Coding.WeeklyCooldownText != "" {
			wait = nr.Coding.WeeklyCooldownText
		}
		if wait != "" {
			sb.WriteString(fmt.Sprintf("编程状态：全部冷却中，最快「%s」约 %s 后恢复\n", nr.Account.Label, wait))
		} else {
			sb.WriteString("编程状态：全部冷却中\n")
		}
	} else {
		sb.WriteString("编程状态：暂无已采集账号额度\n")
	}

	sb.WriteString(fmt.Sprintf("在线节点：%d / %d", countOnline(nodes), len(nodes)))

	ranked := plan.CodingPlan.Ranking
	if len(ranked) == 0 {
		sb.WriteString("\n\n尚无账号快照，请在电脑 Chrome 扩展上报数据。")
		return sb.String()
	}

	sb.WriteString("\n")
	for i, item := range ranked {
		sb.WriteString(fmt.Sprintf("\n%d. %s [%s]", i+1, item.Account.Label, item.Preset.ShortName))
		line := fmt.Sprintf("\n   5H %s", formatPct(item.Coding.RemainingPct))
		if item.Coding.CooldownText != "" {
			line += fmt.Sprintf("(%s重置)", item.Coding.CooldownText)
		}
		line += fmt.Sprintf(" | 周池 %s", formatPct(item.Coding.WeeklyRemainingPct))
		if item.Coding.WeeklyCooldownText != "" {
			line += fmt.Sprintf("(%s)", item.Coding.WeeklyCooldownText)
		}
		sb.WriteString(line)

		if item.Video.Known {
			vid := fmt.Sprintf("\n   AI积分 %d", item.Video.Remaining)
			if item.Video.MonthlyTotal > 0 {
				vid += fmt.Sprintf("/%d", item.Video.MonthlyTotal)
			}
			if item.Video.DaysLeft > 0 {
				vid += fmt.Sprintf(" (%d天清零)", item.Video.DaysLeft)
			}
			sb.WriteString(vid)
		}
	}
	return sb.String()
}

func formatPct(v int) string {
	if v < 0 {
		return "未采集"
	}
	return fmt.Sprintf("%d%%", v)
}

func normalizeQQCommand(raw string) string {
	s := strings.TrimSpace(raw)
	// Strip optional leading slash or group mention leftovers.
	s = strings.TrimLeft(s, "/")
	return strings.ToLower(strings.TrimSpace(s))
}

func isBindCommand(cmd string) bool {
	return cmd == "绑定" || cmd == "bind"
}

func isHelpCommand(cmd string) bool {
	return cmd == "帮助" || cmd == "help" || cmd == "?" || cmd == "？" || cmd == "指令"
}

func isRefreshCommand(cmd string) bool {
	return cmd == "刷新" || cmd == "采集" || cmd == "refresh" || cmd == "同步"
}

func isQuotaCommand(cmd string) bool {
	return cmd == "额度" || cmd == "余额" || cmd == "状态" || cmd == "查额度" || cmd == "查余额" || cmd == "quota" || cmd == "status"
}

func shortOpenID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8] + "..."
}
