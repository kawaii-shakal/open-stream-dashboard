package twitch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func wsURLFromHTTP(httpURL string) string {
	return "ws" + strings.TrimPrefix(httpURL, "http")
}

func writeJSONFrame(t *testing.T, ctx context.Context, conn *websocket.Conn, payload any) {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
		t.Errorf("write frame: %v", err)
	}
}

func welcomeFrame(sessionID string, keepalive int) map[string]any {
	return map[string]any{
		"metadata": map[string]any{
			"message_id":        "welcome-" + sessionID,
			"message_type":      "session_welcome",
			"message_timestamp": "2026-12-23T00:00:00Z",
		},
		"payload": map[string]any{
			"session": map[string]any{
				"id":                        sessionID,
				"keepalive_timeout_seconds": keepalive,
			},
		},
	}
}

func TestEventSubSubscribesDeliversAndDeduplicatesNotifications(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var mu sync.Mutex
	var subRequests []struct {
		auth, clientID, subType, sessionID string
	}
	helix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Type      string `json:"type"`
			Transport struct {
				SessionID string `json:"session_id"`
			} `json:"transport"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode sub body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		subRequests = append(subRequests, struct {
			auth, clientID, subType, sessionID string
		}{r.Header.Get("Authorization"), r.Header.Get("Client-Id"), body.Type, body.Transport.SessionID})
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer helix.Close()

	notifCh := make(chan Notification, 4)
	connectedCh := make(chan ConnectionStatus, 4)

	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		writeJSONFrame(t, ctx, conn, welcomeFrame("sess-1", 10))
		<-connectedCh
		writeJSONFrame(t, ctx, conn, map[string]any{
			"metadata": map[string]any{"message_id": "k1", "message_type": "session_keepalive"},
			"payload":  map[string]any{},
		})
		for _, id := range []string{"m-1", "m-1", "m-2"} {
			writeJSONFrame(t, ctx, conn, map[string]any{
				"metadata": map[string]any{
					"message_id":           id,
					"message_type":         "notification",
					"message_timestamp":    "2026-12-23T00:00:01Z",
					"subscription_type":    "channel.chat.message",
					"subscription_version": "1",
				},
				"payload": map[string]any{
					"event": map[string]any{"message_id": id},
				},
			})
		}
		<-ctx.Done()
	}))
	defer wsServer.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		RunEventSub(ctx, EventSubConfig{
			WSURL:            wsURLFromHTTP(wsServer.URL),
			SubscriptionsURL: helix.URL,
			ClientID:         "cid1234567",
			Token:            func(context.Context, bool) (string, error) { return "tok-1", nil },
			Subscriptions: []SubscriptionSpec{
				{Type: "channel.chat.message", Version: "1", Condition: map[string]string{"broadcaster_user_id": "1", "user_id": "1"}},
				{Type: "channel.chat.clear", Version: "1", Condition: map[string]string{"broadcaster_user_id": "1", "user_id": "1"}},
			},
			OnNotification: func(n Notification) { notifCh <- n },
			OnStatus: func(st ConnectionStatus) {
				if st.State == StateConnected {
					connectedCh <- st
				}
			},
			KeepaliveGrace: 2 * time.Second,
			InitialBackoff: 20 * time.Millisecond,
			MaxBackoff:     100 * time.Millisecond,
		})
	}()

	var gotIDs []string
	for range 2 {
		select {
		case n := <-notifCh:
			gotIDs = append(gotIDs, n.MessageID)
		case <-ctx.Done():
			t.Fatal("timed out waiting for notifications")
		}
	}
	select {
	case extra := <-notifCh:
		t.Fatalf("unexpected duplicate notification: %+v", extra)
	case <-time.After(50 * time.Millisecond):
	}
	if len(gotIDs) != 2 || gotIDs[0] != "m-1" || gotIDs[1] != "m-2" {
		t.Fatalf("got IDs = %v, want [m-1 m-2]", gotIDs)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(subRequests) != 2 {
		t.Fatalf("subRequests = %d, want 2", len(subRequests))
	}
	for _, sr := range subRequests {
		if sr.auth != "Bearer tok-1" || sr.clientID != "cid1234567" || sr.sessionID != "sess-1" {
			t.Fatalf("unexpected sub request: %+v", sr)
		}
	}
	cancel()
	<-done
}

func TestEventSubHandlesSeamlessSessionReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var subPosts atomic.Int32
	helix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subPosts.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer helix.Close()

	oldClosedAfterNewWelcome := make(chan bool, 1)
	var newWelcomed atomic.Bool
	notifCh := make(chan Notification, 2)
	connectedCh := make(chan ConnectionStatus, 4)

	newWS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		newWelcomed.Store(true)
		writeJSONFrame(t, ctx, conn, welcomeFrame("sess-2", 10))
		writeJSONFrame(t, ctx, conn, map[string]any{
			"metadata": map[string]any{
				"message_id":        "after-reconnect",
				"message_type":      "notification",
				"subscription_type": "channel.chat.message",
			},
			"payload": map[string]any{"event": map[string]any{"ok": true}},
		})
		<-ctx.Done()
	}))
	defer newWS.Close()

	oldWS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		writeJSONFrame(t, ctx, conn, welcomeFrame("sess-1", 10))
		<-connectedCh
		writeJSONFrame(t, ctx, conn, map[string]any{
			"metadata": map[string]any{"message_id": "rec-1", "message_type": "session_reconnect"},
			"payload": map[string]any{
				"session": map[string]any{
					"id":            "sess-1",
					"reconnect_url": wsURLFromHTTP(newWS.URL) + "?token=keep-me",
				},
			},
		})
		// Wait for client close after handoff.
		_, _, _ = conn.Read(ctx)
		oldClosedAfterNewWelcome <- newWelcomed.Load()
	}))
	defer oldWS.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		RunEventSub(ctx, EventSubConfig{
			WSURL:            wsURLFromHTTP(oldWS.URL),
			SubscriptionsURL: helix.URL,
			ClientID:         "cid1234567",
			Token:            func(context.Context, bool) (string, error) { return "tok-1", nil },
			Subscriptions:    []SubscriptionSpec{{Type: "channel.chat.message", Version: "1", Condition: map[string]string{"broadcaster_user_id": "1", "user_id": "1"}}},
			OnNotification:   func(n Notification) { notifCh <- n },
			OnStatus: func(st ConnectionStatus) {
				if st.State == StateConnected {
					connectedCh <- st
				}
			},
			KeepaliveGrace: 2 * time.Second,
			InitialBackoff: 20 * time.Millisecond,
			MaxBackoff:     100 * time.Millisecond,
		})
	}()

	select {
	case n := <-notifCh:
		if n.MessageID != "after-reconnect" {
			t.Fatalf("notification ID = %q, want after-reconnect", n.MessageID)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for notification on new socket")
	}
	select {
	case ok := <-oldClosedAfterNewWelcome:
		if !ok {
			t.Fatal("old connection closed before new session_welcome")
		}
	case <-ctx.Done():
		t.Fatal("old connection was not closed after reconnect")
	}
	if got := subPosts.Load(); got != 1 {
		t.Fatalf("subscription POST count = %d, want 1 (no re-subscribe on seamless reconnect)", got)
	}
	cancel()
	<-done
}

func TestEventSubReconnectsWithBackoffAfterKeepaliveTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var conns atomic.Int32
	var timestampsMu sync.Mutex
	var dialTimes []time.Time
	helix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer helix.Close()

	reconnected := make(chan struct{})
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		n := conns.Add(1)
		timestampsMu.Lock()
		dialTimes = append(dialTimes, time.Now())
		timestampsMu.Unlock()
		writeJSONFrame(t, ctx, conn, welcomeFrame("sess-"+string(rune('0'+n)), 1))
		if n == 3 {
			close(reconnected)
		}
		// Never send keepalive so read timeout forces reconnect with backoff.
		<-ctx.Done()
	}))
	defer wsServer.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		RunEventSub(ctx, EventSubConfig{
			WSURL:            wsURLFromHTTP(wsServer.URL),
			SubscriptionsURL: helix.URL,
			ClientID:         "cid1234567",
			Token:            func(context.Context, bool) (string, error) { return "tok-1", nil },
			Subscriptions:    []SubscriptionSpec{{Type: "channel.chat.message", Version: "1", Condition: map[string]string{"broadcaster_user_id": "1", "user_id": "1"}}},
			KeepaliveGrace:   30 * time.Millisecond,
			InitialBackoff:   40 * time.Millisecond,
			MaxBackoff:       160 * time.Millisecond,
		})
	}()

	select {
	case <-reconnected:
	case <-ctx.Done():
		t.Fatal("timed out waiting for reconnects")
	}
	cancel()
	<-done

	timestampsMu.Lock()
	defer timestampsMu.Unlock()
	if len(dialTimes) < 3 {
		t.Fatalf("dial count = %d, want >= 3", len(dialTimes))
	}
	gap1 := dialTimes[1].Sub(dialTimes[0])
	gap2 := dialTimes[2].Sub(dialTimes[1])
	if gap2 <= gap1 {
		t.Fatalf("expected exponential backoff growth: gap1=%v gap2=%v", gap1, gap2)
	}
}

func TestEventSubRefreshesTokenOnHelixUnauthorized(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var refreshCalls atomic.Int32
	var attempts atomic.Int32
	helix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		if r.Header.Get("Authorization") == "Bearer expired-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fresh-tok" {
			t.Errorf("unexpected auth header: %q", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer helix.Close()

	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		writeJSONFrame(t, ctx, conn, welcomeFrame("sess-1", 10))
		<-ctx.Done()
	}))
	defer wsServer.Close()

	connected := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunEventSub(ctx, EventSubConfig{
			WSURL:            wsURLFromHTTP(wsServer.URL),
			SubscriptionsURL: helix.URL,
			ClientID:         "cid1234567",
			Token: func(_ context.Context, forceRefresh bool) (string, error) {
				if forceRefresh {
					refreshCalls.Add(1)
					return "fresh-tok", nil
				}
				return "expired-tok", nil
			},
			Subscriptions: []SubscriptionSpec{{Type: "channel.chat.message", Version: "1", Condition: map[string]string{"broadcaster_user_id": "1", "user_id": "1"}}},
			OnStatus: func(st ConnectionStatus) {
				if st.State == StateConnected {
					select {
					case connected <- struct{}{}:
					default:
					}
				}
			},
			KeepaliveGrace: 2 * time.Second,
			InitialBackoff: 20 * time.Millisecond,
			MaxBackoff:     100 * time.Millisecond,
		})
	}()

	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal("timed out waiting for connected status after refresh")
	}
	cancel()
	<-done
	if refreshCalls.Load() != 1 || attempts.Load() != 2 {
		t.Fatalf("refreshCalls=%d attempts=%d, want 1 and 2", refreshCalls.Load(), attempts.Load())
	}
}
