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
	"gemini-usage-hub/internal/wslagy"
)

type qqRefreshWaiter struct {
	commandID      string
	scene          string
	openID         string
	msgID          string
	nextSeq        int
	expectedNodes  int
	onlyNodePrefix string // 若非空（如 "wsl_"），仅等待匹配的 WSL 实例回报，绝不被慢速/离线 Chrome 扩展阻塞
	reportedNodes  map[string]bool
	staleNodes     map[string]bool
	reportCh       chan struct{}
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

// SyncQQBotMenu pushes the default C2C persistent bottom menu (PUT /v2/menu).
func (s *Server) SyncQQBotMenu(ctx context.Context) error {
	cfg := s.Store.Settings().Notify.QQBot
	if strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.AppSecret) == "" {
		return fmt.Errorf("请先保存 QQ 机器人的 AppID 与 AppSecret")
	}
	if s.Notifier == nil || s.Notifier.QQBot == nil {
		return fmt.Errorf("QQBot 客户端未初始化")
	}
	err := s.Notifier.QQBot.SetC2CMenu(ctx, cfg.APIBaseURL, cfg.AppID, cfg.AppSecret, qqbot.DefaultC2CMenuItems())
	if err != nil {
		if s.QQBot != nil {
			s.QQBot.SetMenuStatus("同步失败：" + err.Error())
		}
		return err
	}
	if s.QQBot != nil {
		s.QQBot.SetMenuStatus("已同步（查额度 / 实时刷新 / 更多）")
	}
	return nil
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
				s.replyQQText(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1, "绑定失败：保存总端配置出错，请查看总端日志。")
				return
			}
			if bound {
				s.replyQQCard(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1,
					"### 绑定成功\n\n> 已将当前会话设为 **GeminiUsage** 专属控制台。\n\n直接使用下方按钮或底部菜单即可操作。",
					"绑定成功！已将当前会话设为 GeminiUsage 专属控制台。\n发送「额度」查快照，「刷新」唤醒本机采集，「节点」看在线浏览器，「帮助」看指令。",
					true,
				)
				return
			}
			// Another message won the race; re-check ownership below.
			cfg = s.Store.Settings().Notify.QQBot
			boundOpenID = strings.TrimSpace(cfg.TargetOpenID)
			boundScene = qqbot.NormalizeScene(cfg.TargetType)
		} else {
			s.replyQQText(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1,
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
		s.replyQQCard(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1,
			"### 已绑定专属会话\n\n> 当前会话已完成主人绑定，直接点击下方操作按钮即可查账。",
			"当前会话已完成绑定。可发送「额度」「刷新」「节点」或「帮助」。",
			true,
		)

	case isHelpCommand(cmdText):
		s.replyQQCard(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1,
			"### GeminiUsage 指令控制台\n\n- **额度**：查看最优账号推荐与双额度看板\n- **刷新**：实时唤醒本机 Chrome 采集并回传最新卡片\n- **节点**：查看各 Chrome Profile 在线与最近上报状态\n- **帮助**：查看本说明",
			"GeminiUsage 指令列表：\n· 额度 — 查看最优账号与双额度快照\n· 刷新 — 实时唤醒本机采集并回传\n· 节点 — 查看各 Chrome Profile 在线状态\n· 帮助 — 查看本指令说明",
			true,
		)

	case isNodesCommand(cmdText):
		md, plain := s.formatQQNodesCard(s.Now())
		s.replyQQCard(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1, md, plain, true)

	case isRefreshCommand(cmdText):
		s.handleQQRefreshCommand(ctx, cfg, msg)

	case isQuotaCommand(cmdText) || cmdText == "":
		md, plain := s.formatQQQuotaCard(s.Now(), "")
		s.replyQQCard(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1, md, plain, true)

	default:
		s.replyQQCard(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1,
			"### 未识别指令\n\n请直接点击下方快捷按钮，或发送「额度」「刷新」「节点」「帮助」。",
			"未识别指令。可发送「额度」「刷新」「节点」或「帮助」。",
			true,
		)
	}
}

func (s *Server) handleQQRefreshCommand(ctx context.Context, cfg model.QQBotConfig, msg qqbot.InboundMessage) {
	now := s.Now()
	s.syncWSLNodesNow()
	_, nodes := s.Store.Snapshot(now)
	online := countOnline(nodes)
	wslCfg := s.Store.Settings().WSL
	wslExpected := len(wslagy.MatchingProfiles(wslCfg, "all"))

	if wslExpected == 0 && online == 0 {
		md, plain := s.formatQQQuotaCard(now, "当前无在线采集节点（缓存快照）")
		s.replyQQCard(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1, md, plain+"\n\n提示：请启用本机 WSL 实例，或确认 Chrome Profile 窗口已打开且扩展已开启。", true)
		return
	}

	cmd, err := s.Store.EnqueueCommand("all", "refresh_now", "qq_bot", now)
	if err != nil {
		s.replyQQText(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1, "下发采集指令失败，请稍后重试。")
		return
	}

	// 若已启用 WSL 受控实例，先注册只关注 WSL 节点前缀的 waiter，避免异步 Chrome Flow 节点拖慢或干扰 QQ 实时回执。
	if wslExpected > 0 {
		s.registerQQRefreshWaiter(cmd.ID, msg, wslExpected, wslagy.NodeIDPrefix)
	} else {
		s.registerQQRefreshWaiter(cmd.ID, msg, online, "")
	}

	wslTriggered := s.TriggerWSLRefreshAsync("all", cmd.ID, "qq_bot")
	wokeLive := s.BroadcastCommand(cmd)
	log.Printf("[qqbot] refresh queued: cmd=%s wslTriggered=%d onlineNodes=%d wokeLiveSSE=%d", cmd.ID, wslTriggered, online, wokeLive)

	var ackText string
	if wslTriggered > 0 {
		ackText = fmt.Sprintf("正在通过本机 WSL 并发查询 %d 个 Antigravity 实例，通常 2–6 秒内返回最新看板...", wslTriggered)
	} else if wokeLive > 0 {
		ackText = fmt.Sprintf("已实时唤醒 %d 个本机 Chrome 节点开始采集，通常 10–25 秒内返回最新看板...", wokeLive)
	} else {
		ackText = fmt.Sprintf("已向 %d 个在线节点下发采集指令，等待回报中（约 1 分钟内返回）...", online)
	}
	s.replyQQText(ctx, cfg, msg.Scene, msg.OpenID, msg.MsgID, 1, ackText)
}

func (s *Server) registerQQRefreshWaiter(commandID string, msg qqbot.InboundMessage, expectedNodes int, onlyNodePrefix string) {
	w := &qqRefreshWaiter{
		commandID:      commandID,
		scene:          msg.Scene,
		openID:         msg.OpenID,
		msgID:          msg.MsgID,
		nextSeq:        2, // Passive reply #1 was the immediate ack; follow-up uses seq=2.
		expectedNodes:  expectedNodes,
		onlyNodePrefix: onlyNodePrefix,
		reportedNodes:  make(map[string]bool),
		staleNodes:     make(map[string]bool),
		reportCh:       make(chan struct{}, 1),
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
		staleCount := len(w.staleNodes)
		s.qqWaitMu.Unlock()
		log.Printf("[qqbot] refresh finish: cmd=%s reported=%d/%d stale=%d timedOut=%v", commandID, reportedCount, w.expectedNodes, staleCount, timedOut)

		cfg := s.Store.Settings().Notify.QQBot
		if !cfg.Enabled || strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.AppSecret) == "" {
			return
		}

		banner := "实时采集已完成"
		if timedOut && reportedCount == 0 {
			banner = "等待采集回报超时（以下为缓存快照）"
		} else if staleCount > 0 {
			banner = "实时采集完成（含未更新的历史缓存）"
		}
		replyCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		md, plain := s.formatQQQuotaCard(s.Now(), banner)
		s.replyQQCard(replyCtx, cfg, w.scene, w.openID, w.msgID, w.nextSeq, md, banner+"：\n"+plain, true)
	}()
}

// notifyQQRefreshReport wakes a pending QQ "刷新" session when a collector reports back.
// Returns true if a QQ refresh waiter owns this commandID.
func (s *Server) notifyQQRefreshReport(commandID, nodeID string, stale bool) bool {
	if commandID == "" {
		return false
	}
	s.qqWaitMu.Lock()
	w, ok := s.qqWaiters[commandID]
	if ok {
		if nodeID == "" {
			nodeID = "unknown"
		}
		if w.onlyNodePrefix != "" && !strings.HasPrefix(nodeID, w.onlyNodePrefix) {
			s.qqWaitMu.Unlock()
			return true
		}
		w.reportedNodes[nodeID] = true
		if stale {
			w.staleNodes[nodeID] = true
		}
		log.Printf("[qqbot] refresh wake: cmd=%s node=%s stale=%v reported=%d/%d", commandID, nodeID, stale, len(w.reportedNodes), w.expectedNodes)
		select {
		case w.reportCh <- struct{}{}:
		default:
		}
	}
	s.qqWaitMu.Unlock()
	return ok
}

func (s *Server) replyQQText(ctx context.Context, cfg model.QQBotConfig, scene, openID, msgID string, msgSeq int, text string) {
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
		log.Printf("[qqbot] text reply failed (scene=%s, seq=%d): %v", scene, msgSeq, err)
	}
}

func (s *Server) replyQQCard(
	ctx context.Context,
	cfg model.QQBotConfig,
	scene, openID, msgID string,
	msgSeq int,
	markdownBody string,
	plainFallback string,
	withActions bool,
) {
	if s.Notifier == nil || s.Notifier.QQBot == nil {
		return
	}
	replyCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	var kb *qqbot.KeyboardPayload
	mdWithCmds := markdownBody
	if withActions {
		kb = qqbot.DefaultActionKeyboard()
		if qqbot.NormalizeScene(scene) == qqbot.SceneC2C {
			mdWithCmds = markdownBody + "\n\n---\n\n快捷操作：" +
				qqbot.CmdEnterTag("额度") + " " +
				qqbot.CmdEnterTag("刷新") + " " +
				qqbot.CmdEnterTag("节点")
		}
	}

	res, err := s.Notifier.QQBot.SendRichMessage(replyCtx, qqbot.RichMessageOptions{
		APIBaseURL:          cfg.APIBaseURL,
		AppID:               cfg.AppID,
		AppSecret:           cfg.AppSecret,
		Scene:               scene,
		OpenID:              openID,
		Markdown:            markdownBody,
		MarkdownWithCmdTags: mdWithCmds,
		PlainFallback:       plainFallback,
		Keyboard:            kb,
		MsgID:               msgID,
		MsgSeq:              msgSeq,
	})
	if err != nil {
		log.Printf("[qqbot] rich reply failed (scene=%s, seq=%d): %v", scene, msgSeq, err)
		return
	}
	if s.QQBot != nil {
		s.QQBot.SetRichMode(res.Mode)
	}
	log.Printf("[qqbot] reply delivered (mode=%s, scene=%s, seq=%d)", res.Mode, scene, msgSeq)
}

func (s *Server) formatQQQuotaCard(now time.Time, banner string) (md string, plain string) {
	data, nodes := s.Store.Snapshot(now)
	holidayAlert := ""
	if data.Settings.Sentinel.Enabled {
		holidayAlert = data.Sentinel.HolidayAlert
		if holidayAlert == "" {
			holidayAlert = sentinel.ComputeHolidayAlert(now)
		}
	}
	plan := advisor.BuildPlan(data.Accounts, now, data.Settings, holidayAlert)
	clockStr := now.Local().Format("15:04")
	onlineCnt := countOnline(nodes)

	var mdB strings.Builder
	var plB strings.Builder

	title := fmt.Sprintf("GeminiUsage 额度看板 · %s", clockStr)
	if banner != "" {
		title = fmt.Sprintf("%s · %s", banner, clockStr)
	}
	mdB.WriteString("### " + title + "\n\n")
	plB.WriteString(title + "\n")

	if bc := plan.CodingPlan.Recommended; bc != nil {
		wTag := ""
		if bc.Coding.PriorityWeight > 0 {
			wTag = fmt.Sprintf("权重 `%.2f×` · ", bc.Coding.PriorityWeight)
		}
		mdStale := ""
		plStale := ""
		if bc.Coding.Stale {
			mdStale = " · ⚠️ **历史缓存**"
			plStale = " [⚠️历史缓存]"
		} else if plan.CodingPlan.HasStaleAccounts {
			mdStale = fmt.Sprintf(" · ⚠️ 另含 `%d` 个缓存账号", plan.Summary.CodingStaleCount)
			plStale = fmt.Sprintf(" [含%d个缓存账号]", plan.Summary.CodingStaleCount)
		}
		mdB.WriteString(fmt.Sprintf("> **编程首选**：**%s**（%s5H `%s` · 周池 `%s`）%s\n",
			bc.Account.Label,
			wTag,
			formatPct(bc.Coding.RemainingPct),
			formatPct(bc.Coding.WeeklyRemainingPct),
			mdStale,
		))
		pwTag := ""
		if bc.Coding.PriorityWeight > 0 {
			pwTag = fmt.Sprintf("权重 %.2f× | ", bc.Coding.PriorityWeight)
		}
		plB.WriteString(fmt.Sprintf("编程首选：%s（%s5H %s / 周池 %s）%s\n",
			bc.Account.Label,
			pwTag,
			formatPct(bc.Coding.RemainingPct),
			formatPct(bc.Coding.WeeklyRemainingPct),
			plStale,
		))
	} else if nr := plan.CodingPlan.NextRecovery; nr != nil {
		wait := nr.Coding.CooldownText
		if nr.Coding.WeeklyRemainingPct == 0 && nr.Coding.WeeklyCooldownText != "" {
			wait = nr.Coding.WeeklyCooldownText
		}
		if wait != "" {
			mdB.WriteString(fmt.Sprintf("> **编程状态**：全部冷却中，最快 **%s**（%s 后恢复）\n", nr.Account.Label, wait))
			plB.WriteString(fmt.Sprintf("编程状态：全部冷却中，最快「%s」约 %s 后恢复\n", nr.Account.Label, wait))
		} else {
			mdB.WriteString("> **编程状态**：全部冷却中\n")
			plB.WriteString("编程状态：全部冷却中\n")
		}
	} else {
		mdB.WriteString("> **编程状态**：暂无已采集账号额度\n")
		plB.WriteString("编程状态：暂无已采集账号额度\n")
	}

	mdB.WriteString(fmt.Sprintf("> **在线采集节点**：`%d / %d` 台\n", onlineCnt, len(nodes)))
	plB.WriteString(fmt.Sprintf("在线节点：%d / %d", onlineCnt, len(nodes)))

	ranked := plan.CodingPlan.Ranking
	if len(ranked) == 0 {
		mdB.WriteString("\n尚无账号快照，请在 Chrome 扩展中执行一次采集。")
		plB.WriteString("\n\n尚无账号快照，请在 Chrome 扩展中执行一次采集。")
		return mdB.String(), plB.String()
	}

	mdB.WriteString("\n---\n")
	plB.WriteString("\n")
	for i, item := range ranked {
		weightSuffix := ""
		if item.Coding.Known && item.Coding.Status != "cooldown" && item.Coding.PriorityWeight > 0 {
			weightSuffix = fmt.Sprintf(" · 权重 %.2f×", item.Coding.PriorityWeight)
		}
		staleBadgeMd := ""
		staleBadgePl := ""
		if item.Coding.Stale {
			staleBadgeMd = " · ⚠️ **采集失败/历史缓存**"
			staleBadgePl = " [⚠️采集失败·历史缓存]"
		}
		mdB.WriteString(fmt.Sprintf("\n**%d. %s** · %s%s%s\n", i+1, item.Account.Label, item.Preset.ShortName, weightSuffix, staleBadgeMd))
		plB.WriteString(fmt.Sprintf("\n%d. %s [%s]%s%s", i+1, item.Account.Label, item.Preset.ShortName, weightSuffix, staleBadgePl))

		if item.Coding.Stale {
			reason := item.Coding.StaleReason
			if reason == "" {
				reason = "未能获取到最新额度数据"
			}
			age := formatRelativeAge(item.Coding.LastSyncedAt, now)
			mdB.WriteString(fmt.Sprintf("- 缓存提示：最近采集失败（%s），以下保留 `%s` 缓存\n", reason, age))
			plB.WriteString(fmt.Sprintf("\n   ⚠️ 采集失败(%s)，以下为%s缓存", reason, age))
		}

		s5h := formatPct(item.Coding.RemainingPct)
		if item.Coding.CooldownText != "" {
			s5h += fmt.Sprintf("（%s重置）", item.Coding.CooldownText)
		}
		sw := formatPct(item.Coding.WeeklyRemainingPct)
		wMeta := make([]string, 0, 2)
		if item.Coding.WeeklyCooldownText != "" {
			wMeta = append(wMeta, item.Coding.WeeklyCooldownText)
		}
		if item.Coding.WeeklyRatePerDay > 0 {
			wMeta = append(wMeta, fmt.Sprintf("%.0f%%/天", item.Coding.WeeklyRatePerDay))
		}
		if len(wMeta) > 0 {
			sw += fmt.Sprintf("（%s）", strings.Join(wMeta, " · "))
		}
		mdB.WriteString(fmt.Sprintf("- 5H 额度：**%s**\n- 周总额度：**%s**\n", s5h, sw))
		plB.WriteString(fmt.Sprintf("\n   5H %s | 周池 %s", s5h, sw))

		if item.Video.Known {
			vid := fmt.Sprintf("%d", item.Video.Remaining)
			if item.Video.MonthlyTotal > 0 {
				vid += fmt.Sprintf(" / %d", item.Video.MonthlyTotal)
			}
			if item.Video.DaysLeft > 0 {
				vid += fmt.Sprintf("（%d天清零）", item.Video.DaysLeft)
			}
			mdB.WriteString(fmt.Sprintf("- AI 点数：**%s**\n", vid))
			plB.WriteString(fmt.Sprintf("\n   AI点数 %s", vid))
		}
	}
	return strings.TrimSpace(mdB.String()), strings.TrimSpace(plB.String())
}

func (s *Server) formatQQNodesCard(now time.Time) (md string, plain string) {
	s.syncWSLNodesNow()
	_, nodes := s.Store.Snapshot(now)
	online := countOnline(nodes)

	var mdB strings.Builder
	var plB strings.Builder
	mdB.WriteString(fmt.Sprintf("### 采集节点状态 · %s\n\n> 当前在线：**%d / %d** 台\n", now.Local().Format("15:04"), online, len(nodes)))
	plB.WriteString(fmt.Sprintf("采集节点状态 (%s)：在线 %d / %d 台", now.Local().Format("15:04"), online, len(nodes)))

	if len(nodes) == 0 {
		mdB.WriteString("\n尚未接入任何 WSL 实例或 Chrome 扩展节点。")
		plB.WriteString("\n尚未接入任何 WSL 实例或 Chrome 扩展节点。")
		return mdB.String(), plB.String()
	}

	mdB.WriteString("\n---\n")
	for _, n := range nodes {
		state := "离线"
		if n.Online {
			state = "在线"
		}
		roleTag := "Chrome·Flow"
		if n.CollectorType == wslagy.CollectorTypeWSL {
			roleTag = "WSL·Antigravity"
		}
		name := n.Label
		if name == "" {
			name = n.NodeID
		}
		email := n.AccountEmail
		if email == "" {
			email = "自动识别"
		}
		warnSuffix := ""
		if n.LastStatus == "warn" && n.LastMessage != "" {
			warnSuffix = " · ⚠️ " + n.LastMessage
		}
		mdB.WriteString(fmt.Sprintf("\n- **%s**（%s · `%s`）· %s%s", name, state, roleTag, email, warnSuffix))
		plB.WriteString(fmt.Sprintf("\n· %s [%s/%s] %s%s", name, state, roleTag, email, warnSuffix))
	}
	return strings.TrimSpace(mdB.String()), strings.TrimSpace(plB.String())
}

func formatRelativeAge(iso string, now time.Time) string {
	if strings.TrimSpace(iso) == "" {
		return "未同步"
	}
	ts, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return "历史"
	}
	sec := int64(now.Sub(ts).Seconds())
	if sec < 0 {
		sec = 0
	}
	if sec < 60 {
		return "刚刚"
	}
	if sec < 3600 {
		return fmt.Sprintf("%d分钟前", sec/60)
	}
	if sec < 86400 {
		return fmt.Sprintf("%d小时前", sec/3600)
	}
	return fmt.Sprintf("%d天前", sec/86400)
}

func formatPct(v int) string {
	if v < 0 {
		return "未采集"
	}
	return fmt.Sprintf("%d%%", v)
}

func normalizeQQCommand(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimLeft(s, "/")
	return strings.ToLower(strings.TrimSpace(s))
}

func isBindCommand(cmd string) bool {
	return cmd == "绑定" || cmd == "bind"
}

func isHelpCommand(cmd string) bool {
	return cmd == "帮助" || cmd == "help" || cmd == "?" || cmd == "？" || cmd == "指令"
}

func isNodesCommand(cmd string) bool {
	return cmd == "节点" || cmd == "nodes" || cmd == "节点状态"
}

func isRefreshCommand(cmd string) bool {
	return cmd == "刷新" || cmd == "采集" || cmd == "实时刷新" || cmd == "refresh" || cmd == "同步"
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
