package twitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

const (
	DefaultEventSubURL           = "wss://eventsub.wss.twitch.tv/ws?keepalive_timeout_seconds=30"
	DefaultHelixSubscriptionsURL = "https://api.twitch.tv/helix/eventsub/subscriptions"
	maxEventSubFrameBytes        = 1 << 20
	dedupWindowSize              = 256
)

type SubscriptionSpec struct {
	Type      string
	Version   string
	Condition map[string]string
}

type Notification struct {
	MessageID           string
	SubscriptionType    string
	SubscriptionVersion string
	Timestamp           string
	Event               json.RawMessage
}

type ConnectionState string

const (
	StateDisconnected ConnectionState = "disconnected"
	StateConnecting   ConnectionState = "connecting"
	StateConnected    ConnectionState = "connected"
	StateReconnecting ConnectionState = "reconnecting"
)

type ConnectionStatus struct {
	State          ConnectionState
	ReconnectCount int
	LastError      string
}

type EventSubConfig struct {
	WSURL            string
	SubscriptionsURL string
	ClientID         string
	Token            func(ctx context.Context, forceRefresh bool) (string, error)
	Subscriptions    []SubscriptionSpec
	OnNotification   func(Notification)
	OnStatus         func(ConnectionStatus)
	HTTPClient       *http.Client
	KeepaliveGrace   time.Duration
	InitialBackoff   time.Duration
	MaxBackoff       time.Duration
}

type eventSubEnvelope struct {
	Metadata struct {
		MessageID           string `json:"message_id"`
		MessageType         string `json:"message_type"`
		MessageTimestamp    string `json:"message_timestamp"`
		SubscriptionType    string `json:"subscription_type"`
		SubscriptionVersion string `json:"subscription_version"`
	} `json:"metadata"`
	Payload struct {
		Session struct {
			ID                      string `json:"id"`
			KeepaliveTimeoutSeconds int    `json:"keepalive_timeout_seconds"`
			ReconnectURL            string `json:"reconnect_url"`
		} `json:"session"`
		Subscription struct {
			Type    string `json:"type"`
			Version string `json:"version"`
			Status  string `json:"status"`
		} `json:"subscription"`
		Event json.RawMessage `json:"event"`
	} `json:"payload"`
}

type seenIDs struct {
	order []string
	set   map[string]struct{}
	limit int
}

func newSeenIDs(limit int) *seenIDs {
	return &seenIDs{
		order: make([]string, 0, limit),
		set:   make(map[string]struct{}, limit),
		limit: limit,
	}
}

func (s *seenIDs) add(id string) bool {
	if id == "" {
		return true
	}
	if _, exists := s.set[id]; exists {
		return false
	}
	if len(s.order) >= s.limit {
		evicted := s.order[0]
		s.order = s.order[1:]
		delete(s.set, evicted)
	}
	s.order = append(s.order, id)
	s.set[id] = struct{}{}
	return true
}

// RunEventSub maintains a Twitch EventSub WebSocket session until ctx is canceled.
func RunEventSub(ctx context.Context, cfg EventSubConfig) {
	cfg = normalizeEventSubConfig(cfg)
	emit := func(st ConnectionStatus) {
		if cfg.OnStatus != nil {
			cfg.OnStatus(st)
		}
	}
	seen := newSeenIDs(dedupWindowSize)
	backoff := cfg.InitialBackoff
	reconnectCount := 0
	everConnected := false

	defer func() {
		emit(ConnectionStatus{
			State:          StateDisconnected,
			ReconnectCount: reconnectCount,
		})
	}()

	for {
		if ctx.Err() != nil {
			return
		}
		state := StateConnecting
		if everConnected || reconnectCount > 0 {
			state = StateReconnecting
		}
		emit(ConnectionStatus{State: state, ReconnectCount: reconnectCount})

		healthy, newReconnects, err := runEventSubSession(ctx, cfg, seen, reconnectCount, func() {
			everConnected = true
		})
		reconnectCount = newReconnects
		if ctx.Err() != nil {
			return
		}
		if healthy {
			backoff = cfg.InitialBackoff
		}
		reconnectCount++
		lastErr := ""
		if err != nil {
			lastErr = err.Error()
		}
		emit(ConnectionStatus{
			State:          StateReconnecting,
			ReconnectCount: reconnectCount,
			LastError:      lastErr,
		})
		if !sleepContext(ctx, backoff) {
			return
		}
		backoff *= 2
		if backoff > cfg.MaxBackoff {
			backoff = cfg.MaxBackoff
		}
	}
}

func normalizeEventSubConfig(cfg EventSubConfig) EventSubConfig {
	if cfg.WSURL == "" {
		cfg.WSURL = DefaultEventSubURL
	}
	if cfg.SubscriptionsURL == "" {
		cfg.SubscriptionsURL = DefaultHelixSubscriptionsURL
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	if cfg.KeepaliveGrace <= 0 {
		cfg.KeepaliveGrace = 5 * time.Second
	}
	if cfg.InitialBackoff <= 0 {
		cfg.InitialBackoff = time.Second
	}
	if cfg.MaxBackoff < cfg.InitialBackoff {
		cfg.MaxBackoff = max(30*time.Second, cfg.InitialBackoff)
	}
	return cfg
}

func welcomeTimeoutFor(grace time.Duration) time.Duration {
	timeout := 15 * time.Second
	if grace > 0 && grace+time.Second < timeout {
		timeout = max(2*time.Second, grace+time.Second)
	}
	return timeout
}

func runEventSubSession(ctx context.Context, cfg EventSubConfig, seen *seenIDs, reconnectCount int, onReady func()) (bool, int, error) {
	if cfg.Token == nil {
		return false, reconnectCount, errors.New("missing token provider")
	}
	welcomeTimeout := welcomeTimeoutFor(cfg.KeepaliveGrace)
	conn, welcome, err := dialAndWelcome(ctx, cfg.WSURL, cfg.HTTPClient, welcomeTimeout)
	if err != nil {
		return false, reconnectCount, err
	}
	defer func() {
		if conn != nil {
			_ = conn.Close(websocket.StatusNormalClosure, "closing")
		}
	}()

	sessionID := welcome.Payload.Session.ID
	keepaliveSec := welcome.Payload.Session.KeepaliveTimeoutSeconds
	if keepaliveSec <= 0 {
		keepaliveSec = 10
	}

	if err := createSubscriptions(ctx, cfg, sessionID); err != nil {
		return false, reconnectCount, err
	}

	onReady()
	if cfg.OnStatus != nil {
		cfg.OnStatus(ConnectionStatus{State: StateConnected, ReconnectCount: reconnectCount})
	}

	healthy := false
	for {
		readTimeout := time.Duration(keepaliveSec)*time.Second + cfg.KeepaliveGrace
		env, err := readEventSubFrame(ctx, conn, readTimeout)
		if err != nil {
			return healthy, reconnectCount, err
		}
		switch env.Metadata.MessageType {
		case "session_keepalive":
			healthy = true
			continue
		case "notification":
			healthy = true
			if !seen.add(env.Metadata.MessageID) {
				continue
			}
			if cfg.OnNotification != nil {
				subType := env.Metadata.SubscriptionType
				if subType == "" {
					subType = env.Payload.Subscription.Type
				}
				subVersion := env.Metadata.SubscriptionVersion
				if subVersion == "" {
					subVersion = env.Payload.Subscription.Version
				}
				cfg.OnNotification(Notification{
					MessageID:           env.Metadata.MessageID,
					SubscriptionType:    subType,
					SubscriptionVersion: subVersion,
					Timestamp:           env.Metadata.MessageTimestamp,
					Event:               append(json.RawMessage(nil), env.Payload.Event...),
				})
			}
		case "session_reconnect":
			reconnectURL := env.Payload.Session.ReconnectURL
			if reconnectURL == "" {
				return true, reconnectCount, errors.New("empty reconnect URL")
			}
			if cfg.OnStatus != nil {
				cfg.OnStatus(ConnectionStatus{State: StateReconnecting, ReconnectCount: reconnectCount})
			}
			// Keep old connection open until the new socket welcomes us; do not modify reconnectURL or re-POST subscriptions.
			newConn, newWelcome, err := dialAndWelcome(ctx, reconnectURL, cfg.HTTPClient, welcomeTimeout)
			if err != nil {
				return true, reconnectCount, fmt.Errorf("seamless reconnect failed: %w", err)
			}
			oldConn := conn
			conn = newConn
			_ = oldConn.Close(websocket.StatusNormalClosure, "reconnected")
			if newWelcome.Payload.Session.KeepaliveTimeoutSeconds > 0 {
				keepaliveSec = newWelcome.Payload.Session.KeepaliveTimeoutSeconds
			}
			reconnectCount++
			if cfg.OnStatus != nil {
				cfg.OnStatus(ConnectionStatus{State: StateConnected, ReconnectCount: reconnectCount})
			}
		case "revocation":
			status := env.Payload.Subscription.Status
			if status == "" {
				status = "revoked"
			}
			return true, reconnectCount, fmt.Errorf("subscription %s revoked: %s", env.Payload.Subscription.Type, status)
		}
	}
}

func dialAndWelcome(ctx context.Context, wsURL string, httpClient *http.Client, timeout time.Duration) (*websocket.Conn, eventSubEnvelope, error) {
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{HTTPClient: httpClient})
	if err != nil {
		return nil, eventSubEnvelope{}, fmt.Errorf("websocket dial failed: %w", err)
	}
	conn.SetReadLimit(maxEventSubFrameBytes)
	env, err := readEventSubFrame(ctx, conn, timeout)
	if err != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "welcome failed")
		return nil, eventSubEnvelope{}, fmt.Errorf("read welcome failed: %w", err)
	}
	if env.Metadata.MessageType != "session_welcome" || env.Payload.Session.ID == "" {
		_ = conn.Close(websocket.StatusProtocolError, "expected session_welcome")
		return nil, eventSubEnvelope{}, errors.New("expected session_welcome frame")
	}
	return conn, env, nil
}

func readEventSubFrame(ctx context.Context, conn *websocket.Conn, timeout time.Duration) (eventSubEnvelope, error) {
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		msgType, data, err := conn.Read(readCtx)
		if err != nil {
			return eventSubEnvelope{}, err
		}
		if msgType != websocket.MessageText {
			continue
		}
		var env eventSubEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			return eventSubEnvelope{}, fmt.Errorf("decode EventSub frame: %w", err)
		}
		return env, nil
	}
}

func createSubscriptions(ctx context.Context, cfg EventSubConfig, sessionID string) error {
	token, err := cfg.Token(ctx, false)
	if err != nil {
		return fmt.Errorf("get access token: %w", err)
	}
	for _, spec := range cfg.Subscriptions {
		payload, err := json.Marshal(map[string]any{
			"type":      spec.Type,
			"version":   spec.Version,
			"condition": spec.Condition,
			"transport": map[string]string{
				"method":     "websocket",
				"session_id": sessionID,
			},
		})
		if err != nil {
			return err
		}
		refreshed := false
		for {
			status, err := postSubscription(ctx, cfg.HTTPClient, cfg.SubscriptionsURL, cfg.ClientID, token, payload)
			if err != nil {
				return fmt.Errorf("subscribe %s: %w", spec.Type, err)
			}
			if status == http.StatusUnauthorized && !refreshed {
				token, err = cfg.Token(ctx, true)
				if err != nil {
					return fmt.Errorf("refresh access token: %w", err)
				}
				refreshed = true
				continue
			}
			if status < 200 || status >= 300 {
				return fmt.Errorf("subscribe %s: status %d", spec.Type, status)
			}
			break
		}
	}
	return nil
}

func postSubscription(ctx context.Context, client *http.Client, endpoint, clientID, token string, body []byte) (int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Client-Id", clientID)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	return resp.StatusCode, nil
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
