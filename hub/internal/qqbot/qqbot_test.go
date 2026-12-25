package qqbot

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestClient_TokenCacheRefreshAndSendText(t *testing.T) {
	var tokenCalls atomic.Int32
	var sendCalls atomic.Int32
	var gotAuth string
	var gotPayload map[string]any

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			n := tokenCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				// Official API may return expires_in as a JSON string.
				_, _ = w.Write([]byte(`{"access_token":"tok-1","expires_in":"7200"}`))
			} else {
				_, _ = w.Write([]byte(`{"access_token":"tok-2","expires_in":7200}`))
			}
		case "/v2/users/openid-alice/messages":
			n := sendCalls.Add(1)
			if n == 1 && r.Header.Get("Authorization") == "QQBot tok-1" {
				// Simulate an early-revoked token so Client must refresh and retry once.
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":11244,"message":"token expired"}`))
				return
			}
			gotAuth = r.Header.Get("Authorization")
			gotPayload = map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&gotPayload)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg-reply-1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	c := NewClient()
	c.TokenURL = ts.URL + "/app/getAppAccessToken"

	msgID, err := c.SendText(context.Background(), MessageOptions{
		APIBaseURL: ts.URL,
		AppID:      "1020001",
		AppSecret:  "secret-xyz",
		Scene:      SceneC2C,
		OpenID:     "openid-alice",
		Content:    "当前额度正常",
		MsgID:      "orig-msg-99",
		MsgSeq:     2,
	})
	if err != nil {
		t.Fatalf("SendText failed: %v", err)
	}
	if msgID != "msg-reply-1" {
		t.Fatalf("expected msg-reply-1, got %q", msgID)
	}
	if tokenCalls.Load() != 2 {
		t.Fatalf("expected 2 token fetches (initial + 401 refresh), got %d", tokenCalls.Load())
	}
	if gotAuth != "QQBot tok-2" {
		t.Fatalf("expected refreshed Authorization header, got %q", gotAuth)
	}
	if gotPayload["msg_id"] != "orig-msg-99" || gotPayload["msg_seq"] != float64(2) || gotPayload["msg_type"] != float64(0) {
		t.Fatalf("unexpected payload: %+v", gotPayload)
	}

	// Second call must reuse cached tok-2 without hitting token endpoint again.
	_, err = c.SendText(context.Background(), MessageOptions{
		APIBaseURL: ts.URL,
		AppID:      "1020001",
		AppSecret:  "secret-xyz",
		Scene:      SceneC2C,
		OpenID:     "openid-alice",
		Content:    "主动提醒",
	})
	if err != nil {
		t.Fatalf("second SendText failed: %v", err)
	}
	if tokenCalls.Load() != 2 {
		t.Fatalf("expected cached token reuse, got %d fetches", tokenCalls.Load())
	}
	if _, hasMsgID := gotPayload["msg_id"]; hasMsgID {
		t.Fatalf("active message must omit msg_id, got %+v", gotPayload)
	}
}

func TestClient_TokenHTTP200BusinessError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":100016,"message":"invalid appid or secret"}`))
	}))
	defer ts.Close()

	c := NewClient()
	c.TokenURL = ts.URL
	_, err := c.GetAccessToken(context.Background(), "bad", "bad")
	if err == nil || !strings.Contains(err.Error(), "100016") {
		t.Fatalf("expected error containing 100016, got %v", err)
	}
}

func TestSanitizeActiveText(t *testing.T) {
	plain := "账号「主号」：5H 82% / 周池 65%"
	if got := SanitizeActiveText(plain); got != plain {
		t.Fatalf("plain text should not change, got %q", got)
	}
	withURL := "检测到重置信号\nhttps://example.com/post/123"
	got := SanitizeActiveText(withURL)
	if strings.Contains(got, "https://") {
		t.Fatalf("expected URL to be sanitized, got %q", got)
	}
}

func TestRunner_GatewayHandshakeHeartbeatAndMessages(t *testing.T) {
	var mu sync.Mutex
	var gotIdentifyIntents int
	var gotIdentifyToken string
	var gotHeartbeats int
	receivedCh := make(chan InboundMessage, 4)

	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			_, _ = w.Write([]byte(`{"access_token":"gw-tok","expires_in":7200}`))
		case "/gateway":
			if r.Header.Get("Authorization") != "QQBot gw-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
			_ = json.NewEncoder(w).Encode(map[string]string{"url": wsURL})
		case "/ws":
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "hijack unsupported", http.StatusInternalServerError)
				return
			}
			secKey := r.Header.Get("Sec-WebSocket-Key")
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()

			accept := computeWSAccept(secKey)
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
				"Upgrade: websocket\r\n" +
				"Connection: Upgrade\r\n" +
				"Sec-WebSocket-Accept: " + accept + "\r\n\r\n")
			// Immediately coalesce Op=10 Hello into the same flush to verify buffered reader safety.
			writeServerWSFrame(rw.Writer, true, wsOpText, []byte(`{"op":10,"d":{"heartbeat_interval":80}}`))
			_ = rw.Flush()

			// Expect Op=2 Identify from client.
			identRaw, err := readMaskedClientFrame(rw.Reader)
			if err != nil {
				return
			}
			var ident struct {
				Op int `json:"op"`
				D  struct {
					Token   string `json:"token"`
					Intents int    `json:"intents"`
				} `json:"d"`
			}
			_ = json.Unmarshal(identRaw, &ident)
			mu.Lock()
			gotIdentifyToken = ident.D.Token
			gotIdentifyIntents = ident.D.Intents
			mu.Unlock()

			// Send READY
			writeServerWSFrame(rw.Writer, true, wsOpText, []byte(`{"op":0,"s":1,"t":"READY","d":{"session_id":"sess-abc","user":{"username":"QuotaBot"}}}`))
			// Send a fragmented C2C_MESSAGE_CREATE frame + an interleaved server Ping!
			c2cEvent := `{"op":0,"s":2,"t":"C2C_MESSAGE_CREATE","d":{"id":"m-c2c-1","content":" 额度 ","author":{"user_openid":"USER_OPENID_1"}}}`
			mid := len(c2cEvent) / 2
			writeServerWSFrame(rw.Writer, false, wsOpText, []byte(c2cEvent[:mid]))
			writeServerWSFrame(rw.Writer, true, wsOpPing, []byte("ping-check"))
			writeServerWSFrame(rw.Writer, true, wsOpContinuation, []byte(c2cEvent[mid:]))

			// Send GROUP_AT_MESSAGE_CREATE
			grpEvent := `{"op":0,"s":3,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"m-grp-1","content":" 刷新","group_openid":"GROUP_OPENID_9","author":{"member_openid":"MEM_7"}}}`
			writeServerWSFrame(rw.Writer, true, wsOpText, []byte(grpEvent))
			_ = rw.Flush()

			// Read Pong + Heartbeat(s) and reply ACK
			for {
				frame, op, err := readMaskedClientFrameOp(rw.Reader)
				if err != nil {
					return
				}
				if op == wsOpClose {
					return
				}
				if op == wsOpText {
					var env wsEnvelope
					if json.Unmarshal(frame, &env) == nil && env.Op == opHeartbeat {
						mu.Lock()
						gotHeartbeats++
						mu.Unlock()
						writeServerWSFrame(rw.Writer, true, wsOpText, []byte(`{"op":11}`))
						_ = rw.Flush()
					}
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	client := NewClient()
	client.TokenURL = ts.URL + "/app/getAppAccessToken"

	runner := NewRunner(
		client,
		func() GatewayConfig {
			return GatewayConfig{
				Enabled:    true,
				AppID:      "app-1",
				AppSecret:  "sec-1",
				APIBaseURL: ts.URL,
				TargetType: SceneC2C,
			}
		},
		func(_ context.Context, msg InboundMessage) {
			receivedCh <- msg
		},
	)

	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		runner.Run(ctx)
	}()

	gotMsgs := make(map[string]InboundMessage)
	deadline := time.After(4 * time.Second)
	for len(gotMsgs) < 2 {
		select {
		case m := <-receivedCh:
			gotMsgs[m.Scene] = m
		case <-deadline:
			cancel()
			<-doneCh
			t.Fatalf("timed out waiting for gateway messages; got=%+v status=%+v", gotMsgs, runner.Status())
		}
	}

	// Wait briefly for at least one heartbeat cycle to pass.
	time.Sleep(150 * time.Millisecond)

	st := runner.Status()
	cancel()
	<-doneCh

	mu.Lock()
	tok := gotIdentifyToken
	intents := gotIdentifyIntents
	hbs := gotHeartbeats
	mu.Unlock()

	if tok != "QQBot gw-tok" {
		t.Fatalf("unexpected Identify token: %q", tok)
	}
	if intents != IntentGroupAndC2C {
		t.Fatalf("expected intents=%d, got %d", IntentGroupAndC2C, intents)
	}
	if hbs < 1 {
		t.Fatalf("expected at least 1 heartbeat, got %d", hbs)
	}
	if st.State != "connected" || st.BotUsername != "QuotaBot" {
		t.Fatalf("unexpected runner status: %+v", st)
	}

	c2c := gotMsgs[SceneC2C]
	if c2c.OpenID != "USER_OPENID_1" || c2c.MsgID != "m-c2c-1" || c2c.Content != "额度" {
		t.Fatalf("unexpected c2c msg: %+v", c2c)
	}
	grp := gotMsgs[SceneGroup]
	if grp.OpenID != "GROUP_OPENID_9" || grp.SenderOpenID != "MEM_7" || grp.Content != "刷新" {
		t.Fatalf("unexpected group msg: %+v", grp)
	}
}

func TestClient_SendRichMessageGracefulDowngradeAndC2CMenu(t *testing.T) {
	var msgCalls int
	var menuSynced bool
	var lastMarkdown string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			_, _ = w.Write([]byte(`{"access_token":"rich-tok","expires_in":7200}`))
		case "/v2/menu":
			if r.Method != http.MethodPut {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			var body struct {
				Menu struct {
					Items []MenuItem `json:"items"`
				} `json:"menu"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Menu.Items) == 3 && body.Menu.Items[0].Name == "查额度" {
				menuSynced = true
			}
			_, _ = w.Write([]byte(`{}`))
		case "/v2/users/u1/messages":
			msgCalls++
			var body struct {
				MsgType  int              `json:"msg_type"`
				Markdown *struct{ Content string `json:"content"` } `json:"markdown"`
				Keyboard *KeyboardPayload `json:"keyboard"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.MsgType == 2 && body.Keyboard != nil {
				// Simulate a bot without custom keyboard permission -> must downgrade to Markdown only.
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"code":40034127,"message":"keyboard not permitted"}`))
				return
			}
			if body.MsgType == 2 && body.Markdown != nil {
				lastMarkdown = body.Markdown.Content
				_, _ = w.Write([]byte(`{"id":"md-ok-1"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"txt-ok-1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	c := NewClient()
	c.TokenURL = ts.URL + "/app/getAppAccessToken"

	if err := c.SetC2CMenu(context.Background(), ts.URL, "app1", "sec1", DefaultC2CMenuItems()); err != nil {
		t.Fatalf("SetC2CMenu failed: %v", err)
	}
	if !menuSynced {
		t.Fatalf("expected PUT /v2/menu with 3 default items")
	}

	// First call tries Markdown+Keyboard (403) -> automatically downgrades to Markdown+CmdTags.
	res1, err := c.SendRichMessage(context.Background(), RichMessageOptions{
		APIBaseURL:          ts.URL,
		AppID:               "app1",
		AppSecret:           "sec1",
		Scene:               SceneC2C,
		OpenID:              "u1",
		Markdown:            "### 额度看板",
		MarkdownWithCmdTags: "### 额度看板\n" + CmdEnterTag("刷新"),
		PlainFallback:       "额度看板",
		Keyboard:            DefaultActionKeyboard(),
		MsgID:               "m1",
		MsgSeq:              1,
	})
	if err != nil {
		t.Fatalf("SendRichMessage failed: %v", err)
	}
	if res1.Mode != "markdown" || res1.MsgID != "md-ok-1" {
		t.Fatalf("expected markdown downgrade, got %+v", res1)
	}
	if !strings.Contains(lastMarkdown, `<qqbot-cmd-enter text="%E5%88%B7%E6%96%B0" />`) {
		t.Fatalf("expected URL-encoded cmd enter tag, got %q", lastMarkdown)
	}
	if msgCalls != 2 {
		t.Fatalf("expected 2 HTTP calls (keyboard denied + markdown ok), got %d", msgCalls)
	}

	// Second call must remember keyboardDenied and go straight to Markdown in 1 HTTP call!
	res2, err := c.SendRichMessage(context.Background(), RichMessageOptions{
		APIBaseURL:          ts.URL,
		AppID:               "app1",
		AppSecret:           "sec1",
		Scene:               SceneC2C,
		OpenID:              "u1",
		Markdown:            "### 额度看板",
		MarkdownWithCmdTags: "### 额度看板",
		PlainFallback:       "额度看板",
		Keyboard:            DefaultActionKeyboard(),
		MsgID:               "m2",
		MsgSeq:              1,
	})
	if err != nil || res2.Mode != "markdown" || msgCalls != 3 {
		t.Fatalf("expected cached downgrade to take 1 call, got res=%+v calls=%d err=%v", res2, msgCalls, err)
	}
}

func writeServerWSFrame(w *bufio.Writer, fin bool, opcode byte, payload []byte) {
	b0 := opcode & 0x0F
	if fin {
		b0 |= 0x80
	}
	_ = w.WriteByte(b0)
	n := len(payload)
	switch {
	case n <= 125:
		_ = w.WriteByte(byte(n))
	case n <= 65535:
		_ = w.WriteByte(126)
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(n))
		_, _ = w.Write(ext[:])
	default:
		_ = w.WriteByte(127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		_, _ = w.Write(ext[:])
	}
	_, _ = w.Write(payload)
}

func readMaskedClientFrame(r *bufio.Reader) ([]byte, error) {
	data, _, err := readMaskedClientFrameOp(r)
	return data, err
}

func readMaskedClientFrameOp(r *bufio.Reader) ([]byte, byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, 0, err
	}
	opcode := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return nil, 0, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return nil, 0, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return nil, 0, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, 0, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i&3]
		}
	}
	return payload, opcode, nil
}
