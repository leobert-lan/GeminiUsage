// Package notify delivers concise push notifications to Bark (iOS), ntfy,
// Tencent Official QQ Bot API v2, legacy OneBot v11, and generic JSON webhooks.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"gemini-usage-hub/internal/model"
	"gemini-usage-hub/internal/qqbot"
)

type Result struct {
	Channel string `json:"channel"`
	OK      bool   `json:"ok"`
	Detail  string `json:"detail"`
}

type Dispatcher struct {
	Client *http.Client
	QQBot  *qqbot.Client
}

func New() *Dispatcher {
	hc := &http.Client{Timeout: 10 * time.Second}
	qc := qqbot.NewClient()
	qc.HTTPClient = hc
	return &Dispatcher{
		Client: hc,
		QQBot:  qc,
	}
}

func (d *Dispatcher) SendAll(ctx context.Context, cfg model.NotifySettings, title, body string) []Result {
	results := make([]Result, 0, 5)

	if cfg.Bark.Enabled && strings.TrimSpace(cfg.Bark.ServerURL) != "" {
		results = append(results, d.sendBark(ctx, cfg.Bark, title, body))
	}
	if cfg.Ntfy.Enabled && strings.TrimSpace(cfg.Ntfy.TopicURL) != "" {
		results = append(results, d.sendNtfy(ctx, cfg.Ntfy, title, body))
	}
	if cfg.QQBot.Enabled && strings.TrimSpace(cfg.QQBot.AppID) != "" && strings.TrimSpace(cfg.QQBot.AppSecret) != "" {
		results = append(results, d.sendQQBot(ctx, cfg.QQBot, title, body))
	}
	if cfg.OneBot.Enabled && strings.TrimSpace(cfg.OneBot.APIBaseURL) != "" && cfg.OneBot.TargetID > 0 {
		results = append(results, d.sendOneBot(ctx, cfg.OneBot, title, body))
	}
	if cfg.Webhook.Enabled && strings.TrimSpace(cfg.Webhook.URL) != "" {
		results = append(results, d.sendWebhook(ctx, cfg.Webhook, title, body))
	}

	return results
}

func (d *Dispatcher) sendQQBot(ctx context.Context, cfg model.QQBotConfig, title, body string) Result {
	if d.QQBot == nil {
		d.QQBot = qqbot.NewClient()
		if d.Client != nil {
			d.QQBot.HTTPClient = d.Client
		}
	}
	msg := qqbot.SanitizeActiveText(fmt.Sprintf("【%s】\n%s", title, body))
	msgID, err := d.QQBot.SendText(ctx, qqbot.MessageOptions{
		APIBaseURL: cfg.APIBaseURL,
		AppID:      cfg.AppID,
		AppSecret:  cfg.AppSecret,
		Scene:      cfg.TargetType,
		OpenID:     cfg.TargetOpenID,
		Content:    msg,
	})
	if err != nil {
		return Result{Channel: "qq_bot", OK: false, Detail: err.Error()}
	}
	if msgID != "" {
		return Result{Channel: "qq_bot", OK: true, Detail: "已送达 (" + msgID + ")"}
	}
	return Result{Channel: "qq_bot", OK: true, Detail: "已送达"}
}

func (d *Dispatcher) sendBark(ctx context.Context, cfg model.BarkConfig, title, body string) Result {
	payload := map[string]string{
		"title": title,
		"body":  body,
	}
	if cfg.Group != "" {
		payload["group"] = cfg.Group
	}
	return d.postJSON(ctx, "bark", strings.TrimRight(cfg.ServerURL, "/"), "", payload)
}

func (d *Dispatcher) sendNtfy(ctx context.Context, cfg model.NtfyConfig, title, body string) Result {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(cfg.TopicURL), strings.NewReader(body))
	if err != nil {
		return Result{Channel: "ntfy", OK: false, Detail: err.Error()}
	}
	req.Header.Set("Title", title)
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	if strings.TrimSpace(cfg.AuthToken) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.AuthToken))
	}
	return d.doRequest("ntfy", req)
}

func (d *Dispatcher) sendOneBot(ctx context.Context, cfg model.OneBotConfig, title, body string) Result {
	base := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	msg := fmt.Sprintf("【%s】\n%s", title, body)
	var endpoint string
	var payload map[string]any
	if strings.EqualFold(cfg.TargetType, "group") {
		endpoint = base + "/send_group_msg"
		payload = map[string]any{
			"group_id": cfg.TargetID,
			"message":  msg,
		}
	} else {
		endpoint = base + "/send_private_msg"
		payload = map[string]any{
			"user_id": cfg.TargetID,
			"message": msg,
		}
	}
	res := d.postJSON(ctx, "qq_onebot", endpoint, strings.TrimSpace(cfg.AccessToken), payload)
	return res
}

func (d *Dispatcher) sendWebhook(ctx context.Context, cfg model.WebhookConfig, title, body string) Result {
	payload := map[string]string{
		"title":  title,
		"body":   body,
		"sentAt": time.Now().UTC().Format(time.RFC3339),
	}
	return d.postJSON(ctx, "webhook", strings.TrimSpace(cfg.URL), "", payload)
}

func (d *Dispatcher) postJSON(ctx context.Context, channel, url, bearer string, payload any) Result {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Result{Channel: channel, OK: false, Detail: err.Error()}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return Result{Channel: channel, OK: false, Detail: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return d.doRequest(channel, req)
}

func (d *Dispatcher) doRequest(channel string, req *http.Request) Result {
	resp, err := d.Client.Do(req)
	if err != nil {
		return Result{Channel: channel, OK: false, Detail: err.Error()}
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode >= 300 {
		return Result{
			Channel: channel,
			OK:      false,
			Detail:  fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes))),
		}
	}
	// OneBot v11 returns HTTP 200 even when delivery fails (status:"failed", retcode!=0).
	if channel == "qq_onebot" && len(respBytes) > 0 {
		var ob struct {
			Status  string `json:"status"`
			Retcode int    `json:"retcode"`
			Message string `json:"message"`
			Wording string `json:"wording"`
		}
		if err := json.Unmarshal(respBytes, &ob); err == nil {
			if strings.EqualFold(ob.Status, "failed") || ob.Retcode != 0 {
				reason := strings.TrimSpace(ob.Wording)
				if reason == "" {
					reason = strings.TrimSpace(ob.Message)
				}
				if reason == "" {
					reason = fmt.Sprintf("retcode=%d", ob.Retcode)
				}
				return Result{
					Channel: channel,
					OK:      false,
					Detail:  fmt.Sprintf("OneBot 错误 (%d): %s", ob.Retcode, reason),
				}
			}
		}
	}
	return Result{Channel: channel, OK: true, Detail: fmt.Sprintf("HTTP %d", resp.StatusCode)}
}
