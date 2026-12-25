package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gemini-usage-hub/internal/model"
)

func TestDispatcher_BarkNtfyAndQQOneBot(t *testing.T) {
	var gotBark, gotNtfy, gotQQ bool

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bark/testkey":
			gotBark = true
		case "/ntfy/topic":
			if r.Header.Get("Title") != "" {
				gotNtfy = true
			}
		case "/onebot/send_private_msg":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if r.Header.Get("Authorization") == "Bearer secret-qq" && body["user_id"] == float64(123456) {
				gotQQ = true
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ts.Close()

	cfg := model.NotifySettings{
		Bark:   model.BarkConfig{Enabled: true, ServerURL: ts.URL + "/bark/testkey", Group: "AI"},
		Ntfy:   model.NtfyConfig{Enabled: true, TopicURL: ts.URL + "/ntfy/topic"},
		OneBot: model.OneBotConfig{Enabled: true, APIBaseURL: ts.URL + "/onebot", AccessToken: "secret-qq", TargetType: "private", TargetID: 123456},
	}

	d := New()
	results := d.SendAll(context.Background(), cfg, "测试标题", "测试内容")
	if len(results) != 3 {
		t.Fatalf("expected 3 delivery results, got %d", len(results))
	}
	for _, r := range results {
		if !r.OK {
			t.Fatalf("channel %s failed: %s", r.Channel, r.Detail)
		}
	}
	if !gotBark || !gotNtfy || !gotQQ {
		t.Fatalf("missing callbacks: bark=%v ntfy=%v qq=%v", gotBark, gotNtfy, gotQQ)
	}
}

func TestDispatcher_QQOneBotSurfacesHTTP200ApplicationFailure(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"failed","retcode":1200,"wording":"好友不存在"}`))
	}))
	defer ts.Close()

	d := New()
	results := d.SendAll(context.Background(), model.NotifySettings{
		OneBot: model.OneBotConfig{
			Enabled:    true,
			APIBaseURL: ts.URL,
			TargetType: "private",
			TargetID:   999999,
		},
	}, "测试", "内容")

	if len(results) != 1 || results[0].OK {
		t.Fatalf("expected OneBot retcode=1200 to fail, got %+v", results)
	}
}

func TestDispatcher_OfficialQQBotV2ActivePush(t *testing.T) {
	var gotAuth string
	var gotContent string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			_, _ = w.Write([]byte(`{"access_token":"official-tok","expires_in":7200}`))
		case "/v2/users/openid-owner/messages":
			gotAuth = r.Header.Get("Authorization")
			var body struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotContent = body.Content
			_, _ = w.Write([]byte(`{"id":"qq-msg-1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	d := New()
	d.QQBot.TokenURL = ts.URL + "/app/getAppAccessToken"

	results := d.SendAll(context.Background(), model.NotifySettings{
		QQBot: model.QQBotConfig{
			Enabled:      true,
			AppID:        "1020001",
			AppSecret:    "sec",
			TargetType:   "c2c",
			TargetOpenID: "openid-owner",
			APIBaseURL:   ts.URL,
		},
	}, "测试标题", "正文含链接\nhttps://example.com/a")

	if len(results) != 1 || !results[0].OK || results[0].Channel != "qq_bot" {
		t.Fatalf("expected qq_bot success, got %+v", results)
	}
	if gotAuth != "QQBot official-tok" {
		t.Fatalf("expected QQBot auth header, got %q", gotAuth)
	}
	if gotContent == "" || gotContent == "正文含链接\nhttps://example.com/a" {
		t.Fatalf("expected sanitized content with title, got %q", gotContent)
	}

	// Unbound OpenID should surface an actionable failure instead of silently skipping.
	unbound := d.SendAll(context.Background(), model.NotifySettings{
		QQBot: model.QQBotConfig{
			Enabled:    true,
			AppID:      "1020001",
			AppSecret:  "sec",
			APIBaseURL: ts.URL,
		},
	}, "测试", "内容")
	if len(unbound) != 1 || unbound[0].OK {
		t.Fatalf("expected unbound qq_bot to fail with hint, got %+v", unbound)
	}
}
