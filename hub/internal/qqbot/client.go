// Package qqbot OpenAPI v2 HTTP client: OAuth2 access_token caching,
// WebSocket gateway discovery, and C2C/Group text message delivery.
//
// 协议契约样例：
//  1. 换票 POST https://bots.qq.com/app/getAppAccessToken
//     请求: {"appId":"102000000","clientSecret":"***"}
//     响应: {"access_token":"...","expires_in":"7200"}（注意 expires_in 可能为字符串或整数，业务错误时 HTTP 仍可能返回 200）
//  2. 网关 GET https://api.sgroup.qq.com/gateway
//     头:   Authorization: QQBot <access_token>
//     响应: {"url":"wss://api.sgroup.qq.com/websocket"}
//  3. 发信 POST https://api.sgroup.qq.com/v2/users/{user_openid}/messages
//     (或群聊 /v2/groups/{group_openid}/messages)
//     请求: {"content":"...","msg_type":0,"msg_id":"...","msg_seq":1}
//     约定: 主动消息省略 msg_id 与 msg_seq；被动回复携带原消息 msg_id 并保证 msg_seq 递增以避开 40054005 去重。
package qqbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultTokenURL   = "https://bots.qq.com/app/getAppAccessToken"
	DefaultAPIBaseURL = "https://api.sgroup.qq.com"

	SceneC2C   = "c2c"
	SceneGroup = "group"
)

// flexInt parses JSON fields that Tencent's token endpoint may return as either
// a quoted string ("7200") or an integer (7200).
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		unq, err := strconv.Unquote(s)
		if err != nil {
			return err
		}
		if strings.TrimSpace(unq) == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseInt(strings.TrimSpace(unq), 10, 64)
		if err != nil {
			return err
		}
		*f = flexInt(v)
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return err
	}
	*f = flexInt(v)
	return nil
}

type cachedToken struct {
	appID     string
	appSecret string
	value     string
	expiresAt time.Time
}

type capabilityCache struct {
	keyboardDenied bool
	markdownDenied bool
}

// Client handles OAuth2 token caching and QQ Bot OpenAPI v2 calls.
type Client struct {
	HTTPClient *http.Client
	TokenURL   string
	Now        func() time.Time

	mu    sync.Mutex
	token cachedToken
	caps  map[string]capabilityCache
}

func NewClient() *Client {
	return &Client{
		HTTPClient: &http.Client{Timeout: 12 * time.Second},
		TokenURL:   DefaultTokenURL,
		Now:        time.Now,
		caps:       make(map[string]capabilityCache),
	}
}

func (c *Client) getCapability(appKey string) capabilityCache {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.caps == nil {
		return capabilityCache{}
	}
	return c.caps[appKey]
}

func (c *Client) markKeyboardDenied(appKey string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.caps == nil {
		c.caps = make(map[string]capabilityCache)
	}
	st := c.caps[appKey]
	st.keyboardDenied = true
	c.caps[appKey] = st
}

func (c *Client) markMarkdownDenied(appKey string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.caps == nil {
		c.caps = make(map[string]capabilityCache)
	}
	st := c.caps[appKey]
	st.markdownDenied = true
	c.caps[appKey] = st
}

// ResetCapabilities clears cached feature-denial flags (e.g. after switching Bot credentials).
func (c *Client) ResetCapabilities() {
	c.mu.Lock()
	c.caps = make(map[string]capabilityCache)
	c.mu.Unlock()
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) tokenEndpoint() string {
	if strings.TrimSpace(c.TokenURL) != "" {
		return strings.TrimSpace(c.TokenURL)
	}
	return DefaultTokenURL
}

// NormalizeAPIBase returns the canonical API host (defaults to https://api.sgroup.qq.com).
func NormalizeAPIBase(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return DefaultAPIBaseURL
	}
	return s
}

// NormalizeScene maps user-facing targetType strings to "c2c" or "group".
func NormalizeScene(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), SceneGroup) {
		return SceneGroup
	}
	return SceneC2C
}

// InvalidateToken clears the cached OAuth2 token so the next request refreshes it.
func (c *Client) InvalidateToken() {
	c.mu.Lock()
	c.token = cachedToken{}
	c.mu.Unlock()
}

// GetAccessToken returns a valid cached access_token or fetches a new one.
func (c *Client) GetAccessToken(ctx context.Context, appID, appSecret string) (string, error) {
	appID = strings.TrimSpace(appID)
	appSecret = strings.TrimSpace(appSecret)
	if appID == "" || appSecret == "" {
		return "", errors.New("缺少 QQ 机器人 AppID 或 AppSecret")
	}

	c.mu.Lock()
	if c.token.value != "" &&
		c.token.appID == appID &&
		c.token.appSecret == appSecret &&
		c.now().Before(c.token.expiresAt) {
		tok := c.token.value
		c.mu.Unlock()
		return tok, nil
	}
	c.mu.Unlock()

	reqBody, _ := json.Marshal(map[string]string{
		"appId":        appID,
		"clientSecret": appSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenEndpoint(), bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("换票请求失败: %w", err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var parsed struct {
		AccessToken string  `json:"access_token"`
		ExpiresIn   flexInt `json:"expires_in"`
		Code        int     `json:"code"`
		Message     string  `json:"message"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("换票响应解析失败 (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	// Tencent's token endpoint may return HTTP 200 with a non-zero business code.
	if resp.StatusCode >= 300 || parsed.Code != 0 || strings.TrimSpace(parsed.AccessToken) == "" {
		detail := strings.TrimSpace(parsed.Message)
		if detail == "" {
			detail = strings.TrimSpace(string(raw))
		}
		if parsed.Code != 0 {
			return "", fmt.Errorf("QQBot 换票失败 (%d): %s", parsed.Code, detail)
		}
		return "", fmt.Errorf("QQBot 换票失败 (HTTP %d): %s", resp.StatusCode, detail)
	}

	ttlSec := int64(parsed.ExpiresIn)
	if ttlSec <= 0 {
		ttlSec = 7200
	}
	// Refresh 60s before official expiry to avoid edge-of-window 401 failures.
	margin := int64(60)
	if ttlSec <= 90 {
		margin = ttlSec / 3
	}
	expiresAt := c.now().Add(time.Duration(ttlSec-margin) * time.Second)

	c.mu.Lock()
	c.token = cachedToken{
		appID:     appID,
		appSecret: appSecret,
		value:     parsed.AccessToken,
		expiresAt: expiresAt,
	}
	c.mu.Unlock()
	return parsed.AccessToken, nil
}

// GetGatewayURL calls GET /gateway to obtain the official WebSocket gateway URL.
func (c *Client) GetGatewayURL(ctx context.Context, apiBase, appID, appSecret string) (string, error) {
	endpoint := NormalizeAPIBase(apiBase) + "/gateway"
	raw, err := c.doAuthJSON(ctx, http.MethodGet, endpoint, appID, appSecret, nil)
	if err != nil {
		return "", err
	}
	var parsed struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || strings.TrimSpace(parsed.URL) == "" {
		return "", fmt.Errorf("解析网关地址失败: %s", strings.TrimSpace(string(raw)))
	}
	return strings.TrimSpace(parsed.URL), nil
}

// MessageOptions configures a QQ Bot v2 C2C or Group text message.
type MessageOptions struct {
	APIBaseURL string
	AppID      string
	AppSecret  string
	Scene      string // "c2c" | "group"
	OpenID     string // user_openid or group_openid
	Content    string
	MsgID      string // Empty => active message; non-empty => passive reply within 60 min
	MsgSeq     int    // Must increment per reply sharing the same MsgID (avoids 40054005 dedup)
}

// SendText delivers a plain-text message (msg_type = 0) via QQ Bot API v2.
func (c *Client) SendText(ctx context.Context, opts MessageOptions) (string, error) {
	openID := strings.TrimSpace(opts.OpenID)
	if openID == "" {
		return "", errors.New("尚未绑定 OpenID，请先在 QQ 中给机器人发送「绑定」")
	}

	scene := NormalizeScene(opts.Scene)
	base := NormalizeAPIBase(opts.APIBaseURL)
	var endpoint string
	if scene == SceneGroup {
		endpoint = base + "/v2/groups/" + url.PathEscape(openID) + "/messages"
	} else {
		endpoint = base + "/v2/users/" + url.PathEscape(openID) + "/messages"
	}

	payload := struct {
		Content string `json:"content"`
		MsgType int    `json:"msg_type"`
		MsgID   string `json:"msg_id,omitempty"`
		MsgSeq  int    `json:"msg_seq,omitempty"`
	}{
		Content: opts.Content,
		MsgType: 0,
	}
	if strings.TrimSpace(opts.MsgID) != "" {
		payload.MsgID = strings.TrimSpace(opts.MsgID)
		seq := opts.MsgSeq
		if seq <= 0 {
			seq = 1
		}
		payload.MsgSeq = seq
	}

	raw, err := c.doAuthJSON(ctx, http.MethodPost, endpoint, opts.AppID, opts.AppSecret, payload)
	if err != nil {
		return "", err
	}
	var respObj struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &respObj)
	return respObj.ID, nil
}

// doAuthJSON performs an authorized QQBot OpenAPI call and retries once on HTTP 401
// in case the cached OAuth2 access_token was revoked early.
func (c *Client) doAuthJSON(ctx context.Context, method, endpoint, appID, appSecret string, body any) ([]byte, error) {
	var bodyBytes []byte
	if body != nil {
		var err error
		bodyBytes, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}

	for attempt := 0; attempt < 2; attempt++ {
		tok, err := c.GetAccessToken(ctx, appID, appSecret)
		if err != nil {
			return nil, err
		}

		var reader io.Reader
		if len(bodyBytes) > 0 {
			reader = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "QQBot "+tok)
		if len(bodyBytes) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.httpClient().Do(req)
		if err != nil {
			return nil, err
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			c.InvalidateToken()
			continue
		}

		var apiErr struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &apiErr)

		if resp.StatusCode >= 300 || apiErr.Code != 0 {
			detail := strings.TrimSpace(apiErr.Message)
			if detail == "" {
				detail = strings.TrimSpace(string(raw))
			}
			if apiErr.Code != 0 {
				return nil, fmt.Errorf("QQBot API 错误 (%d): %s", apiErr.Code, detail)
			}
			return nil, fmt.Errorf("QQBot API 错误 (HTTP %d): %s", resp.StatusCode, detail)
		}
		return raw, nil
	}
	return nil, errors.New("QQBot API 鉴权失败")
}

// SanitizeActiveText replaces bare http/https URLs in active notifications so
// Tencent's official plain-text URL filter does not reject the push.
func SanitizeActiveText(text string) string {
	if !strings.Contains(text, "http://") && !strings.Contains(text, "https://") {
		return text
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 1 && (strings.HasPrefix(fields[0], "http://") || strings.HasPrefix(fields[0], "https://")) {
			out = append(out, "（原链接请在总端网页查看）")
			continue
		}
		replaced := line
		for _, tok := range fields {
			if strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") {
				replaced = strings.ReplaceAll(replaced, tok, "[链接见总端]")
			}
		}
		out = append(out, replaced)
	}
	return strings.Join(out, "\n")
}
