// Package qqbot rich-UI extensions: native C2C/Group Markdown cards (msg_type=2),
// inline keyboard buttons with automatic graceful downgrade, clickable
// <qqbot-cmd-enter> capsules, and C2C persistent bottom menus (PUT /v2/menu).
//
// 契约样例：
//  1. 底部自定义菜单 PUT https://api.sgroup.qq.com/v2/menu（仅单聊生效，一级按钮名<=10字符/5汉字）
//     {"menu":{"items":[{"name":"查额度","type":"send_message","send_message":"额度"}]}}
//  2. 原生 Markdown + 按钮 POST /v2/users/{openid}/messages
//     {"msg_type":2,"markdown":{"content":"..."},"keyboard":{"content":{"rows":[...]}},"msg_id":"...","msg_seq":1}
//
// 优雅降级不变量：
//   - 优先尝试 Markdown + 自定义按钮（keyboard）；若腾讯返回权限/参数错误，自动缓存该能力受限状态，
//     立即降级为「原生 Markdown + <qqbot-cmd-enter> 内嵌点击指令」；若 Markdown 亦受限，再降级为纯文本。
//   - 业务校验失败（非 40054005）未被平台消费，因此降级重发仍可复用原 (msg_id, msg_seq)。
package qqbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// MenuSubItem represents a second-level C2C menu item (max 14 chars / 7 Chinese chars).
type MenuSubItem struct {
	Name        string `json:"name"`
	Type        string `json:"type"` // "send_message" | "link"
	SendMessage string `json:"send_message,omitempty"`
	Link        string `json:"link,omitempty"`
}

// MenuItem represents a top-level C2C bottom menu item (max 10 chars / 5 Chinese chars).
type MenuItem struct {
	Name         string        `json:"name"`
	Type         string        `json:"type"` // "send_message" | "link" | "menu" | "switch"
	SendMessage  string        `json:"send_message,omitempty"`
	Link         string        `json:"link,omitempty"`
	SubMenuItems []MenuSubItem `json:"sub_menu_items,omitempty"`
}

// DefaultC2CMenuItems returns the clean 3-slot GeminiUsage bottom menu for QQ C2C chat.
func DefaultC2CMenuItems() []MenuItem {
	return []MenuItem{
		{
			Name:        "查额度",
			Type:        "send_message",
			SendMessage: "额度",
		},
		{
			Name:        "实时刷新",
			Type:        "send_message",
			SendMessage: "刷新",
		},
		{
			Name: "更多",
			Type: "menu",
			SubMenuItems: []MenuSubItem{
				{Name: "节点状态", Type: "send_message", SendMessage: "节点"},
				{Name: "指令帮助", Type: "send_message", SendMessage: "帮助"},
			},
		},
	}
}

// KeyboardButton defines a single QQ inline button under a Markdown message.
type KeyboardButton struct {
	ID         string             `json:"id"`
	RenderData KeyboardRenderData `json:"render_data"`
	Action     KeyboardAction     `json:"action"`
}

type KeyboardRenderData struct {
	Label        string `json:"label"`
	VisitedLabel string `json:"visited_label"`
	Style        int    `json:"style"` // 0: gray outline, 1: blue outline
}

type KeyboardAction struct {
	Type          int                `json:"type"` // 0: link, 1: callback, 2: command
	Permission    KeyboardPermission `json:"permission"`
	Data          string             `json:"data"`
	Enter         bool               `json:"enter,omitempty"` // For type=2: auto-send command on tap
	UnsupportTips string             `json:"unsupport_tips"`
}

type KeyboardPermission struct {
	Type int `json:"type"` // 2: everyone in this chat
}

type KeyboardRow struct {
	Buttons []KeyboardButton `json:"buttons"`
}

type KeyboardContent struct {
	Rows []KeyboardRow `json:"rows"`
}

type KeyboardPayload struct {
	Content *KeyboardContent `json:"content,omitempty"`
}

// DefaultActionKeyboard returns a compact single-row action bar for quota cards.
func DefaultActionKeyboard() *KeyboardPayload {
	return &KeyboardPayload{
		Content: &KeyboardContent{
			Rows: []KeyboardRow{
				{
					Buttons: []KeyboardButton{
						{
							ID: "btn_quota",
							RenderData: KeyboardRenderData{
								Label:        "查额度",
								VisitedLabel: "查额度",
								Style:        0,
							},
							Action: KeyboardAction{
								Type:          2,
								Permission:    KeyboardPermission{Type: 2},
								Data:          "额度",
								Enter:         true,
								UnsupportTips: "请升级手机 QQ 后使用按钮，或直接发送「额度」",
							},
						},
						{
							ID: "btn_refresh",
							RenderData: KeyboardRenderData{
								Label:        "实时刷新",
								VisitedLabel: "刷新中",
								Style:        1,
							},
							Action: KeyboardAction{
								Type:          2,
								Permission:    KeyboardPermission{Type: 2},
								Data:          "刷新",
								Enter:         true,
								UnsupportTips: "请升级手机 QQ 后使用按钮，或直接发送「刷新」",
							},
						},
						{
							ID: "btn_nodes",
							RenderData: KeyboardRenderData{
								Label:        "节点状态",
								VisitedLabel: "节点状态",
								Style:        0,
							},
							Action: KeyboardAction{
								Type:          2,
								Permission:    KeyboardPermission{Type: 2},
								Data:          "节点",
								Enter:         true,
								UnsupportTips: "请升级手机 QQ 后使用按钮，或直接发送「节点」",
							},
						},
					},
				},
			},
		},
	}
}

// CmdEnterTag formats an official C2C clickable Markdown command tag (<qqbot-cmd-enter />).
// Official spec requires URL-encoding the text attribute.
func CmdEnterTag(cmd string) string {
	return fmt.Sprintf(`<qqbot-cmd-enter text="%s" />`, url.QueryEscape(strings.TrimSpace(cmd)))
}

// RichMessageOptions specifies a Markdown card with optional inline buttons and
// plain-text fallback so delivery succeeds across all QQ Bot permission tiers.
type RichMessageOptions struct {
	APIBaseURL          string
	AppID               string
	AppSecret           string
	Scene               string // "c2c" | "group"
	OpenID              string
	Markdown            string           // Markdown body when keyboard buttons are attached
	MarkdownWithCmdTags string           // Markdown body with inline <qqbot-cmd-enter> capsules (used if keyboard denied)
	PlainFallback       string           // Plain text fallback (msg_type = 0) if Markdown itself is denied
	Keyboard            *KeyboardPayload // Optional inline button bar
	MsgID               string
	MsgSeq              int
}

// RichDeliveryResult reports which rendering tier actually succeeded.
type RichDeliveryResult struct {
	MsgID string
	Mode  string // "markdown+keyboard" | "markdown" | "text"
}

// SetC2CMenu updates the global C2C bottom custom menu via PUT /v2/menu.
func (c *Client) SetC2CMenu(ctx context.Context, apiBase, appID, appSecret string, items []MenuItem) error {
	endpoint := NormalizeAPIBase(apiBase) + "/v2/menu"
	payload := map[string]any{
		"menu": map[string]any{
			"items": items,
		},
	}
	_, err := c.doAuthJSON(ctx, http.MethodPut, endpoint, appID, appSecret, payload)
	return err
}

// SendRichMessage attempts Markdown+Keyboard -> Markdown -> PlainText with cached capability downgrade.
func (c *Client) SendRichMessage(ctx context.Context, opts RichMessageOptions) (RichDeliveryResult, error) {
	openID := strings.TrimSpace(opts.OpenID)
	if openID == "" {
		return RichDeliveryResult{}, errors.New("尚未绑定 OpenID，请先在 QQ 中给机器人发送「绑定」")
	}

	appKey := strings.TrimSpace(opts.AppID) + "|" + NormalizeAPIBase(opts.APIBaseURL)
	capState := c.getCapability(appKey)

	// Tier 1: Native Markdown + Custom Inline Keyboard
	if opts.Keyboard != nil && !capState.keyboardDenied && !capState.markdownDenied && strings.TrimSpace(opts.Markdown) != "" {
		msgID, err := c.postMarkdown(ctx, opts, opts.Markdown, opts.Keyboard)
		if err == nil {
			return RichDeliveryResult{MsgID: msgID, Mode: "markdown+keyboard"}, nil
		}
		if !isRichUnsupportedErr(err) {
			return RichDeliveryResult{}, err
		}
		c.markKeyboardDenied(appKey)
	}

	// Tier 2: Native Markdown (with inline <qqbot-cmd-enter> capsules for C2C)
	mdBody := strings.TrimSpace(opts.MarkdownWithCmdTags)
	if mdBody == "" {
		mdBody = strings.TrimSpace(opts.Markdown)
	}
	if !capState.markdownDenied && mdBody != "" {
		msgID, err := c.postMarkdown(ctx, opts, mdBody, nil)
		if err == nil {
			return RichDeliveryResult{MsgID: msgID, Mode: "markdown"}, nil
		}
		if !isRichUnsupportedErr(err) {
			return RichDeliveryResult{}, err
		}
		c.markMarkdownDenied(appKey)
	}

	// Tier 3: Guaranteed Plain Text fallback
	fallback := opts.PlainFallback
	if strings.TrimSpace(fallback) == "" {
		fallback = opts.Markdown
	}
	msgID, err := c.SendText(ctx, MessageOptions{
		APIBaseURL: opts.APIBaseURL,
		AppID:      opts.AppID,
		AppSecret:  opts.AppSecret,
		Scene:      opts.Scene,
		OpenID:     opts.OpenID,
		Content:    SanitizeActiveText(fallback),
		MsgID:      opts.MsgID,
		MsgSeq:     opts.MsgSeq,
	})
	if err != nil {
		return RichDeliveryResult{}, err
	}
	return RichDeliveryResult{MsgID: msgID, Mode: "text"}, nil
}

func (c *Client) postMarkdown(ctx context.Context, opts RichMessageOptions, mdContent string, kb *KeyboardPayload) (string, error) {
	scene := NormalizeScene(opts.Scene)
	base := NormalizeAPIBase(opts.APIBaseURL)
	var endpoint string
	if scene == SceneGroup {
		endpoint = base + "/v2/groups/" + url.PathEscape(strings.TrimSpace(opts.OpenID)) + "/messages"
	} else {
		endpoint = base + "/v2/users/" + url.PathEscape(strings.TrimSpace(opts.OpenID)) + "/messages"
	}

	type mdObj struct {
		Content string `json:"content"`
	}
	payload := struct {
		MsgType  int              `json:"msg_type"`
		Markdown mdObj            `json:"markdown"`
		Keyboard *KeyboardPayload `json:"keyboard,omitempty"`
		MsgID    string           `json:"msg_id,omitempty"`
		MsgSeq   int              `json:"msg_seq,omitempty"`
	}{
		MsgType:  2,
		Markdown: mdObj{Content: mdContent},
		Keyboard: kb,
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

// isRichUnsupportedErr distinguishes platform feature/permission denials (which should
// gracefully downgrade) from transient network, auth, or dedup failures.
func isRichUnsupportedErr(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	// Do not downgrade on dedup (40054005), expired msg_id (40034005), or non-friend (40054004).
	if strings.Contains(s, "40054005") || strings.Contains(s, "40034005") || strings.Contains(s, "40054004") {
		return false
	}
	if strings.Contains(s, "qqbot api 错误") {
		return true
	}
	return false
}
