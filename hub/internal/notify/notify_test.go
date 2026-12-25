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
