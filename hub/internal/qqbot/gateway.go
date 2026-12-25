// Package qqbot WebSocket Gateway supervisor: connects outbound to Tencent's
// official QQ Bot gateway, subscribes ONLY to GROUP_AND_C2C_EVENT (1 << 25),
// maintains heartbeats/auto-resume, and supports live hot-reload when Web UI
// settings change.
//
// 网关状态机与不变量：
//   - 仅订阅 IntentGroupAndC2C (1 << 25 = 33554432)，避免拉入无关频道事件。
//   - 仅保留单连接单分片 [0, 1]，适配个人助手低占用场景。
//   - 支持 Reload() 热切换凭证：保存新 AppID/AppSecret 后立即断开旧连接并重连，无需重启总端。
//   - 连续 2 次心跳未收到 Op=11 ACK 时主动断开重连，防止 NAT/弱网半开假死。
package qqbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// IntentGroupAndC2C subscribes to C2C_MESSAGE_CREATE and GROUP_AT_MESSAGE_CREATE.
	IntentGroupAndC2C = 1 << 25

	opDispatch        = 0
	opHeartbeat       = 1
	opIdentify        = 2
	opResume          = 6
	opReconnect       = 7
	opInvalidSession  = 9
	opHello           = 10
	opHeartbeatAck    = 11
)

// GatewayConfig is the minimal configuration snapshot required by Runner.
type GatewayConfig struct {
	Enabled      bool
	AppID        string
	AppSecret    string
	APIBaseURL   string
	TargetType   string
	TargetOpenID string
}

// InboundMessage is a normalized private (C2C) or group @mention event.
type InboundMessage struct {
	Scene        string // "c2c" | "group"
	OpenID       string // user_openid (C2C) or group_openid (Group)
	SenderOpenID string // user_openid (C2C) or member_openid (Group)
	MsgID        string // Original message ID for passive replies
	Content      string // Trimmed text content
	Timestamp    string
}

// RuntimeStatus is exposed to the Web UI settings modal for live diagnostics.
type RuntimeStatus struct {
	Enabled           bool   `json:"enabled"`
	State             string `json:"state"` // "disabled" | "connecting" | "connected" | "error"
	BotUsername       string `json:"botUsername,omitempty"`
	ConnectedAt       string `json:"connectedAt,omitempty"`
	LastError         string `json:"lastError,omitempty"`
	LastInboundAt     string `json:"lastInboundAt,omitempty"`
	LastInboundOpenID string `json:"lastInboundOpenId,omitempty"`
	RichMode          string `json:"richMode,omitempty"`   // "markdown+keyboard" | "markdown" | "text"
	MenuStatus        string `json:"menuStatus,omitempty"` // Live result of PUT /v2/menu sync
}

type wsEnvelope struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d,omitempty"`
	S  int64           `json:"s,omitempty"`
	T  string          `json:"t,omitempty"`
}

// Runner supervises the outbound QQ Bot WebSocket Gateway lifecycle.
type Runner struct {
	Client       *Client
	ConfigSource func() GatewayConfig
	OnMessage    func(ctx context.Context, msg InboundMessage)
	Logger       *log.Logger

	reloadCh chan struct{}

	mu     sync.RWMutex
	status RuntimeStatus
}

func NewRunner(client *Client, cfgSource func() GatewayConfig, onMessage func(ctx context.Context, msg InboundMessage)) *Runner {
	if client == nil {
		client = NewClient()
	}
	return &Runner{
		Client:       client,
		ConfigSource: cfgSource,
		OnMessage:    onMessage,
		reloadCh:     make(chan struct{}, 1),
		status:       RuntimeStatus{State: "disabled"},
	}
}

func (r *Runner) logf(format string, args ...any) {
	if r.Logger != nil {
		r.Logger.Printf("[qqbot] "+format, args...)
		return
	}
	log.Printf("[qqbot] "+format, args...)
}

// Reload interrupts the current gateway session (if any) and re-reads ConfigSource.
func (r *Runner) Reload() {
	select {
	case r.reloadCh <- struct{}{}:
	default:
	}
}

// Status returns a concurrency-safe snapshot of current WebSocket health.
func (r *Runner) Status() RuntimeStatus {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.status
}

// SetRichMode records the latest successful delivery tier for UI diagnostics.
func (r *Runner) SetRichMode(mode string) {
	r.updateStatus(func(st *RuntimeStatus) {
		st.RichMode = mode
	})
}

// SetMenuStatus records the latest C2C custom menu sync result for UI diagnostics.
func (r *Runner) SetMenuStatus(status string) {
	r.updateStatus(func(st *RuntimeStatus) {
		st.MenuStatus = status
	})
}

func (r *Runner) updateStatus(fn func(*RuntimeStatus)) {
	r.mu.Lock()
	fn(&r.status)
	r.mu.Unlock()
}

// Run blocks until parentCtx is canceled, supervising reconnects and hot-reloads.
func (r *Runner) Run(parentCtx context.Context) {
	var sessionID string
	var lastSeq int64
	var lastCredKey string
	backoff := 2 * time.Second

	for {
		if parentCtx.Err() != nil {
			return
		}

		cfg := GatewayConfig{}
		if r.ConfigSource != nil {
			cfg = r.ConfigSource()
		}

		if !cfg.Enabled || strings.TrimSpace(cfg.AppID) == "" || strings.TrimSpace(cfg.AppSecret) == "" {
			sessionID = ""
			lastSeq = 0
			lastCredKey = ""
			backoff = 2 * time.Second
			r.updateStatus(func(st *RuntimeStatus) {
				st.Enabled = cfg.Enabled
				st.State = "disabled"
				st.BotUsername = ""
				st.ConnectedAt = ""
				if cfg.Enabled {
					st.LastError = "请填写 AppID 与 AppSecret"
				} else {
					st.LastError = ""
				}
			})

			select {
			case <-parentCtx.Done():
				return
			case <-r.reloadCh:
				continue
			}
		}

		credKey := strings.TrimSpace(cfg.AppID) + "|" + strings.TrimSpace(cfg.AppSecret) + "|" + NormalizeAPIBase(cfg.APIBaseURL)
		if credKey != lastCredKey {
			sessionID = ""
			lastSeq = 0
			lastCredKey = credKey
			backoff = 2 * time.Second
			r.Client.InvalidateToken()
			r.Client.ResetCapabilities()
			r.updateStatus(func(st *RuntimeStatus) {
				st.RichMode = ""
				st.MenuStatus = ""
			})
		}

		r.updateStatus(func(st *RuntimeStatus) {
			st.Enabled = true
			st.State = "connecting"
		})

		sessCtx, cancelSess := context.WithCancel(parentCtx)
		reloadTriggered := make(chan struct{}, 1)
		watchDone := make(chan struct{})
		go func() {
			defer close(watchDone)
			select {
			case <-r.reloadCh:
				select {
				case reloadTriggered <- struct{}{}:
				default:
				}
				cancelSess()
			case <-sessCtx.Done():
			}
		}()

		nextSessID, nextSeq, resetSession, wasConnected, err := r.runOnce(sessCtx, cfg, sessionID, lastSeq)
		cancelSess()
		<-watchDone

		if parentCtx.Err() != nil {
			return
		}

		select {
		case <-reloadTriggered:
			// Settings changed; re-evaluate immediately without backoff delay.
			backoff = 2 * time.Second
			continue
		default:
		}

		if resetSession {
			sessionID = ""
			lastSeq = 0
		} else {
			sessionID = nextSessID
			lastSeq = nextSeq
		}

		if wasConnected {
			backoff = 2 * time.Second
		}

		if err != nil {
			r.logf("gateway disconnected: %v (retry in %s)", err, backoff)
			r.updateStatus(func(st *RuntimeStatus) {
				st.Enabled = true
				st.State = "error"
				st.LastError = err.Error()
			})
		}

		timer := time.NewTimer(backoff)
		select {
		case <-parentCtx.Done():
			timer.Stop()
			return
		case <-r.reloadCh:
			timer.Stop()
			backoff = 2 * time.Second
		case <-timer.C:
			if backoff < 60*time.Second {
				backoff *= 2
				if backoff > 60*time.Second {
					backoff = 60 * time.Second
				}
			}
		}
	}
}

func (r *Runner) runOnce(
	ctx context.Context,
	cfg GatewayConfig,
	resumeSessionID string,
	resumeSeq int64,
) (sessionID string, lastSeq int64, resetSession bool, wasConnected bool, err error) {
	sessionID = resumeSessionID
	lastSeq = resumeSeq

	token, err := r.Client.GetAccessToken(ctx, cfg.AppID, cfg.AppSecret)
	if err != nil {
		return sessionID, lastSeq, false, false, err
	}
	gwURL, err := r.Client.GetGatewayURL(ctx, cfg.APIBaseURL, cfg.AppID, cfg.AppSecret)
	if err != nil {
		return sessionID, lastSeq, false, false, err
	}

	ws, err := dialWS(ctx, gwURL)
	if err != nil {
		return sessionID, lastSeq, false, false, err
	}
	defer ws.Close()

	// Ensure cancellation unblocks ws.ReadText immediately.
	stopCloser := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = ws.Close()
		case <-stopCloser:
		}
	}()
	defer close(stopCloser)

	// 1. Expect Op=10 Hello with heartbeat_interval
	rawHello, err := ws.ReadText()
	if err != nil {
		return sessionID, lastSeq, shouldResetOnErr(err), false, fmt.Errorf("read hello: %w", err)
	}
	var env wsEnvelope
	if err := json.Unmarshal(rawHello, &env); err != nil {
		return sessionID, lastSeq, false, false, fmt.Errorf("parse hello: %w", err)
	}
	if env.Op != opHello {
		return sessionID, lastSeq, false, false, fmt.Errorf("expected hello op=10, got op=%d", env.Op)
	}
	var hello struct {
		HeartbeatInterval int64 `json:"heartbeat_interval"`
	}
	if err := json.Unmarshal(env.D, &hello); err != nil || hello.HeartbeatInterval <= 0 {
		hello.HeartbeatInterval = 30000
	}

	// 2. Send Resume (Op=6) if we have a prior session, otherwise Identify (Op=2)
	if sessionID != "" && lastSeq > 0 {
		resumeFrame, _ := json.Marshal(map[string]any{
			"op": opResume,
			"d": map[string]any{
				"token":      "QQBot " + token,
				"session_id": sessionID,
				"seq":        lastSeq,
			},
		})
		if err := ws.WriteText(resumeFrame); err != nil {
			return sessionID, lastSeq, false, false, fmt.Errorf("send resume: %w", err)
		}
	} else {
		identFrame, _ := json.Marshal(map[string]any{
			"op": opIdentify,
			"d": map[string]any{
				"token":   "QQBot " + token,
				"intents": IntentGroupAndC2C,
				"shard":   []int{0, 1},
				"properties": map[string]string{
					"$os":      runtime.GOOS,
					"$browser": "gemini-usage-hub",
					"$device":  "gemini-usage-hub",
				},
			},
		})
		if err := ws.WriteText(identFrame); err != nil {
			return sessionID, lastSeq, false, false, fmt.Errorf("send identify: %w", err)
		}
	}

	// 3. Start heartbeat loop
	var seqAtomic atomic.Int64
	seqAtomic.Store(lastSeq)
	var unacked atomic.Int32

	hbCtx, cancelHB := context.WithCancel(ctx)
	defer cancelHB()

	hbInterval := time.Duration(hello.HeartbeatInterval) * time.Millisecond
	if hbInterval < 50*time.Millisecond {
		hbInterval = 50 * time.Millisecond
	}

	go func() {
		ticker := time.NewTicker(hbInterval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				if unacked.Load() >= 2 {
					r.logf("heartbeat ack timeout, closing socket to reconnect")
					_ = ws.Close()
					return
				}
				unacked.Add(1)
				if err := sendHeartbeat(ws, seqAtomic.Load()); err != nil {
					_ = ws.Close()
					return
				}
			}
		}
	}()

	// 4. Main dispatch loop
	for {
		raw, err := ws.ReadText()
		if err != nil {
			reset := shouldResetOnErr(err)
			if isAuthCloseErr(err) {
				r.Client.InvalidateToken()
			}
			return sessionID, seqAtomic.Load(), reset, wasConnected, err
		}

		var msg wsEnvelope
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		if msg.S > 0 {
			seqAtomic.Store(msg.S)
		}

		switch msg.Op {
		case opHeartbeatAck:
			unacked.Store(0)
		case opHeartbeat:
			_ = sendHeartbeat(ws, seqAtomic.Load())
		case opReconnect:
			return sessionID, seqAtomic.Load(), false, wasConnected, errors.New("gateway requested reconnect (op=7)")
		case opInvalidSession:
			var resumable bool
			_ = json.Unmarshal(msg.D, &resumable)
			return sessionID, seqAtomic.Load(), !resumable, wasConnected, errors.New("invalid gateway session (op=9)")
		case opDispatch:
			switch msg.T {
			case "READY":
				var ready struct {
					SessionID string `json:"session_id"`
					User      struct {
						Username string `json:"username"`
					} `json:"user"`
				}
				_ = json.Unmarshal(msg.D, &ready)
				if ready.SessionID != "" {
					sessionID = ready.SessionID
				}
				wasConnected = true
				r.logf("connected (bot=%q, session=%s)", ready.User.Username, maskPrefix(sessionID))
				r.updateStatus(func(st *RuntimeStatus) {
					st.Enabled = true
					st.State = "connected"
					st.BotUsername = ready.User.Username
					st.ConnectedAt = time.Now().UTC().Format(time.RFC3339)
					st.LastError = ""
				})
				// Best-effort initial sync of the C2C bottom custom menu once per session connect.
				go func(c GatewayConfig) {
					if r.Status().MenuStatus != "" {
						return
					}
					menuCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
					defer cancel()
					if err := r.Client.SetC2CMenu(menuCtx, c.APIBaseURL, c.AppID, c.AppSecret, DefaultC2CMenuItems()); err != nil {
						r.logf("c2c menu auto-sync skipped/failed: %v", err)
						r.SetMenuStatus("未开通或受限：" + err.Error())
					} else {
						r.logf("c2c bottom menu synced (查额度 / 实时刷新 / 更多)")
						r.SetMenuStatus("已同步（查额度 / 实时刷新 / 更多）")
					}
				}(cfg)
			case "RESUMED":
				wasConnected = true
				r.logf("session resumed")
				r.updateStatus(func(st *RuntimeStatus) {
					st.Enabled = true
					st.State = "connected"
					st.ConnectedAt = time.Now().UTC().Format(time.RFC3339)
					st.LastError = ""
				})
			case "C2C_MESSAGE_CREATE":
				if inbound, ok := parseC2CMessage(msg.D); ok {
					r.dispatchInbound(ctx, inbound)
				}
			case "GROUP_AT_MESSAGE_CREATE":
				if inbound, ok := parseGroupAtMessage(msg.D); ok {
					r.dispatchInbound(ctx, inbound)
				}
			}
		}
	}
}

func (r *Runner) dispatchInbound(ctx context.Context, msg InboundMessage) {
	r.updateStatus(func(st *RuntimeStatus) {
		st.LastInboundAt = time.Now().UTC().Format(time.RFC3339)
		st.LastInboundOpenID = msg.OpenID
	})
	if r.OnMessage != nil {
		go r.OnMessage(ctx, msg)
	}
}

func parseC2CMessage(raw json.RawMessage) (InboundMessage, bool) {
	var ev struct {
		ID        string `json:"id"`
		Content   string `json:"content"`
		Timestamp string `json:"timestamp"`
		Author    struct {
			ID         string `json:"id"`
			UserOpenID string `json:"user_openid"`
		} `json:"author"`
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return InboundMessage{}, false
	}
	openID := strings.TrimSpace(ev.Author.UserOpenID)
	if openID == "" {
		openID = strings.TrimSpace(ev.Author.ID)
	}
	if openID == "" {
		return InboundMessage{}, false
	}
	return InboundMessage{
		Scene:        SceneC2C,
		OpenID:       openID,
		SenderOpenID: openID,
		MsgID:        strings.TrimSpace(ev.ID),
		Content:      strings.TrimSpace(ev.Content),
		Timestamp:    strings.TrimSpace(ev.Timestamp),
	}, true
}

func parseGroupAtMessage(raw json.RawMessage) (InboundMessage, bool) {
	var ev struct {
		ID          string `json:"id"`
		Content     string `json:"content"`
		Timestamp   string `json:"timestamp"`
		GroupOpenID string `json:"group_openid"`
		GroupID     string `json:"group_id"`
		Author      struct {
			ID           string `json:"id"`
			MemberOpenID string `json:"member_openid"`
		} `json:"author"`
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return InboundMessage{}, false
	}
	groupID := strings.TrimSpace(ev.GroupOpenID)
	if groupID == "" {
		groupID = strings.TrimSpace(ev.GroupID)
	}
	if groupID == "" {
		return InboundMessage{}, false
	}
	sender := strings.TrimSpace(ev.Author.MemberOpenID)
	if sender == "" {
		sender = strings.TrimSpace(ev.Author.ID)
	}
	return InboundMessage{
		Scene:        SceneGroup,
		OpenID:       groupID,
		SenderOpenID: sender,
		MsgID:        strings.TrimSpace(ev.ID),
		Content:      strings.TrimSpace(ev.Content),
		Timestamp:    strings.TrimSpace(ev.Timestamp),
	}, true
}

func sendHeartbeat(ws *wsConn, seq int64) error {
	var d any
	if seq > 0 {
		d = seq
	}
	frame, _ := json.Marshal(map[string]any{
		"op": opHeartbeat,
		"d":  d,
	})
	return ws.WriteText(frame)
}

func shouldResetOnErr(err error) bool {
	var ce *WSCloseError
	if !errors.As(err, &ce) {
		return false
	}
	switch ce.Code {
	case 4004, 4006, 4007, 4009, 4010, 4011, 4012, 4013, 4014, 4914, 4915:
		return true
	default:
		return false
	}
}

func isAuthCloseErr(err error) bool {
	var ce *WSCloseError
	return errors.As(err, &ce) && ce.Code == 4004
}

func maskPrefix(s string) string {
	if len(s) <= 8 {
		return s
	}
	return s[:8] + "..."
}
