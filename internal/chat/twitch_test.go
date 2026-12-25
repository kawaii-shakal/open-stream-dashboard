package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/twitch"
)

type fakeSessionSource struct {
	mu        sync.Mutex
	session   twitch.Session
	listeners map[int]func(twitch.Session)
	nextID    int
}

func (f *fakeSessionSource) Session() twitch.Session {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.session
}

func (f *fakeSessionSource) AccessToken(context.Context) (string, error) {
	return "fake-token", nil
}

func (f *fakeSessionSource) RefreshToken(context.Context) (string, error) {
	return "fake-token", nil
}

func (f *fakeSessionSource) OnChange(fn func(twitch.Session)) func() {
	f.mu.Lock()
	if f.listeners == nil {
		f.listeners = make(map[int]func(twitch.Session))
	}
	f.nextID++
	id := f.nextID
	f.listeners[id] = fn
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		delete(f.listeners, id)
		f.mu.Unlock()
	}
}

func (f *fakeSessionSource) set(s twitch.Session) {
	f.mu.Lock()
	f.session = s
	out := make([]func(twitch.Session), 0, len(f.listeners))
	for _, fn := range f.listeners {
		out = append(out, fn)
	}
	f.mu.Unlock()
	for _, fn := range out {
		fn(s)
	}
}

func TestMapTwitchChatMessageHandlesFragmentsActionAndReply(t *testing.T) {
	raw := json.RawMessage(`{
		"chatter_user_login": "ViewerOne",
		"chatter_user_name": "ViewerOne",
		"message_id": "msg-123",
		"color": "#11AA22",
		"badges": [{"set_id": "moderator"}, {"set_id": "subscriber"}],
		"message": {
			"text": "\u0001ACTION Привет Kappa мир\u0001",
			"fragments": [
				{"type": "text", "text": "\u0001ACTION Привет "},
				{"type": "emote", "text": "Kappa", "emote": {"id": "25"}},
				{"type": "text", "text": " мир\u0001"}
			]
		},
		"reply": {
			"parent_message_id": "parent-1",
			"parent_user_name": "Host",
			"parent_message_body": "Добро пожаловать"
		}
	}`)
	msg, err := mapTwitchChatMessage(raw, "2026-12-23T03:00:00.123456789Z")
	if err != nil {
		t.Fatal(err)
	}
	if msg.ID != "msg-123" || msg.Source != "twitch" || msg.Author != "ViewerOne" || msg.Login != "viewerone" || msg.Color != "#11AA22" || msg.Kind != "action" {
		t.Fatalf("unexpected msg header: %+v", msg)
	}
	if !slices.Equal(msg.Badges, []string{"moderator", "subscriber"}) {
		t.Fatalf("badges = %v", msg.Badges)
	}
	if msg.Text != "Привет Kappa мир" {
		t.Fatalf("text = %q, want %q", msg.Text, "Привет Kappa мир")
	}
	if msg.Timestamp != "2026-12-23T03:00:00Z" {
		t.Fatalf("timestamp = %q", msg.Timestamp)
	}
	if len(msg.Emotes) != 1 || msg.Emotes[0].ID != "25" || msg.Emotes[0].Start != 7 || msg.Emotes[0].End != 12 {
		t.Fatalf("emotes = %+v, want Kappa at rune [7:12]", msg.Emotes)
	}
	if msg.Emotes[0].URL != "https://static-cdn.jtvnw.net/emoticons/v2/25/default/dark/2.0" {
		t.Fatalf("emote URL = %q", msg.Emotes[0].URL)
	}
	if msg.ReplyTo == nil || msg.ReplyTo.MessageID != "parent-1" || msg.ReplyTo.Author != "Host" || msg.ReplyTo.Text != "Добро пожаловать" {
		t.Fatalf("reply = %+v", msg.ReplyTo)
	}

	// Invalid color and unsafe emote ID are stripped.
	badRaw := json.RawMessage(`{
		"chatter_user_login": "bad",
		"message_id": "msg-bad",
		"color": "red;url(x)",
		"message": {
			"text": "hi bad",
			"fragments": [
				{"type": "text", "text": "hi "},
				{"type": "emote", "text": "bad", "emote": {"id": "../evil"}}
			]
		}
	}`)
	badMsg, err := mapTwitchChatMessage(badRaw, "invalid-time")
	if err != nil {
		t.Fatal(err)
	}
	if badMsg.Color != "" || len(badMsg.Emotes) != 0 || badMsg.Author != "bad" || badMsg.Kind != "chat" {
		t.Fatalf("unsafe fields leaked: %+v", badMsg)
	}
}

func TestRegisterLiveStreamsMessagesModerationAndStatus(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var subsMu sync.Mutex
	var subTypes []string
	allSubscribed := make(chan struct{}, 1)
	helix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Type string `json:"type"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		subsMu.Lock()
		subTypes = append(subTypes, body.Type)
		if len(subTypes) == 4 {
			select {
			case allSubscribed <- struct{}{}:
			default:
			}
		}
		subsMu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer helix.Close()

	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		send := func(v any) {
			b, _ := json.Marshal(v)
			_ = conn.Write(ctx, websocket.MessageText, b)
		}
		send(map[string]any{
			"metadata": map[string]any{"message_id": "w1", "message_type": "session_welcome"},
			"payload":  map[string]any{"session": map[string]any{"id": "s1", "keepalive_timeout_seconds": 10}},
		})
		<-allSubscribed
		send(map[string]any{
			"metadata": map[string]any{"message_id": "n1", "message_type": "notification", "subscription_type": "channel.chat.message", "message_timestamp": "2026-12-23T03:00:00Z"},
			"payload": map[string]any{"event": map[string]any{
				"chatter_user_login": "alice",
				"chatter_user_name":  "Alice",
				"message_id":         "chat-1",
				"color":              "#00FF88",
				"message":            map[string]any{"text": "Hello live!"},
			}},
		})
		send(map[string]any{
			"metadata": map[string]any{"message_id": "n2", "message_type": "notification", "subscription_type": "channel.chat.message_delete"},
			"payload":  map[string]any{"event": map[string]any{"message_id": "chat-1"}},
		})
		send(map[string]any{
			"metadata": map[string]any{"message_id": "n3", "message_type": "notification", "subscription_type": "channel.chat.clear_user_messages"},
			"payload":  map[string]any{"event": map[string]any{"target_user_login": "Alice"}},
		})
		send(map[string]any{
			"metadata": map[string]any{"message_id": "n4", "message_type": "notification", "subscription_type": "channel.chat.clear"},
			"payload":  map[string]any{"event": map[string]any{}},
		})
		<-ctx.Done()
	}))
	defer wsServer.Close()

	var bus events.Bus
	ch, stop := bus.Subscribe()
	defer stop()
	mux := http.NewServeMux()
	src := &fakeSessionSource{}
	registerLive(ctx, mux, &bus, src, LiveConfig{
		WSURL:            "ws" + strings.TrimPrefix(wsServer.URL, "http"),
		SubscriptionsURL: helix.URL,
		KeepaliveGrace:   2 * time.Second,
		InitialBackoff:   20 * time.Millisecond,
		MaxBackoff:       100 * time.Millisecond,
	})

	getStatus := func() Status {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/chat/status", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status HTTP %d", w.Code)
		}
		var st Status
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	if st := getStatus(); st.State != "disconnected" {
		t.Fatalf("initial status = %+v, want disconnected", st)
	}

	src.set(twitch.Session{ClientID: "cid1234567", UserID: "99", Login: "streamer", Scopes: []string{"user:read:chat"}, Active: true})

	gotChat, gotDeleteMsg, gotDeleteUser, gotClear := false, false, false, false
	for !(gotChat && gotDeleteMsg && gotDeleteUser && gotClear) {
		select {
		case ev := <-ch:
			switch ev.Topic {
			case "chat":
				var msg Message
				if err := json.Unmarshal([]byte(ev.Data), &msg); err != nil {
					t.Fatal(err)
				}
				if msg.ID == "chat-1" && msg.Source == "twitch" && msg.Text == "Hello live!" {
					gotChat = true
				}
			case "chat.delete":
				var del DeleteEvent
				if err := json.Unmarshal([]byte(ev.Data), &del); err != nil {
					t.Fatal(err)
				}
				if del.MessageID == "chat-1" {
					gotDeleteMsg = true
				}
				if del.Login == "alice" {
					gotDeleteUser = true
				}
			case "chat.clear":
				gotClear = true
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for events: chat=%v delMsg=%v delUser=%v clear=%v", gotChat, gotDeleteMsg, gotDeleteUser, gotClear)
		}
	}

	if st := getStatus(); st.State != "connected" || st.Channel != "streamer" {
		t.Fatalf("connected status = %+v", st)
	}

	// Logout disconnects live chat cleanly.
	src.set(twitch.Session{})
	deadline := time.Now().Add(time.Second)
	for getStatus().State != "disconnected" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if st := getStatus(); st.State != "disconnected" || st.Channel != "" {
		t.Fatalf("status after logout = %+v, want disconnected", st)
	}
}
