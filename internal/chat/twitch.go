package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/twitch"
)

const (
	actionPrefix    = "\x01ACTION "
	actionSuffix    = "\x01"
	maxStatusErrLen = 160
)

var safeEmoteID = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

type LiveConfig struct {
	WSURL            string
	SubscriptionsURL string
	HTTPClient       *http.Client
	KeepaliveGrace   time.Duration
	InitialBackoff   time.Duration
	MaxBackoff       time.Duration
}

type sessionSource interface {
	Session() twitch.Session
	AccessToken(ctx context.Context) (string, error)
	RefreshToken(ctx context.Context) (string, error)
	OnChange(fn func(twitch.Session)) func()
}

type liveManager struct {
	ctx  context.Context
	bus  *events.Bus
	auth sessionSource
	cfg  LiveConfig

	mu     sync.Mutex
	key    string
	gen    uint64
	cancel context.CancelFunc
	done   chan struct{}
	status Status
}

// RegisterLive wires Twitch EventSub chat ingestion and GET /chat/status into mux.
func RegisterLive(ctx context.Context, mux *http.ServeMux, bus *events.Bus, auth *twitch.Auth) {
	registerLive(ctx, mux, bus, auth, LiveConfig{})
}

func registerLive(ctx context.Context, mux *http.ServeMux, bus *events.Bus, auth sessionSource, cfg LiveConfig) {
	m := &liveManager{
		ctx:    ctx,
		bus:    bus,
		auth:   auth,
		cfg:    cfg,
		status: Status{State: string(twitch.StateDisconnected)},
	}
	mux.HandleFunc("GET /chat/status", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		st := m.status
		m.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(st)
	})
	if auth == nil {
		return
	}
	// Subscribe before reading initial session so transitions cannot be missed.
	unsub := auth.OnChange(m.reconcile)
	m.reconcile(auth.Session())
	go func() {
		<-ctx.Done()
		unsub()
		m.stop()
	}()
}

func (m *liveManager) stop() {
	m.mu.Lock()
	cancel := m.cancel
	done := m.done
	m.key = ""
	m.gen++
	m.cancel = nil
	m.done = nil
	m.status = Status{State: string(twitch.StateDisconnected)}
	st := m.status
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	_ = PublishStatus(m.bus, st)
}

func (m *liveManager) reconcile(s twitch.Session) {
	if !s.Active || s.UserID == "" || m.ctx.Err() != nil {
		m.stop()
		return
	}
	key := s.ClientID + ":" + s.UserID
	m.mu.Lock()
	if m.key == key && m.cancel != nil {
		m.mu.Unlock()
		return
	}
	oldCancel := m.cancel
	oldDone := m.done
	m.gen++
	gen := m.gen
	m.key = key
	runCtx, cancel := context.WithCancel(m.ctx)
	done := make(chan struct{})
	m.cancel = cancel
	m.done = done
	m.status = Status{State: string(twitch.StateConnecting), Channel: s.Login}
	initialStatus := m.status
	m.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}
	if oldDone != nil {
		<-oldDone
	}
	_ = PublishStatus(m.bus, initialStatus)

	condition := map[string]string{
		"broadcaster_user_id": s.UserID,
		"user_id":             s.UserID,
	}
	subs := []twitch.SubscriptionSpec{
		{Type: "channel.chat.message", Version: "1", Condition: condition},
		{Type: "channel.chat.message_delete", Version: "1", Condition: condition},
		{Type: "channel.chat.clear", Version: "1", Condition: condition},
		{Type: "channel.chat.clear_user_messages", Version: "1", Condition: condition},
	}

	go func() {
		defer close(done)
		twitch.RunEventSub(runCtx, twitch.EventSubConfig{
			WSURL:            m.cfg.WSURL,
			SubscriptionsURL: m.cfg.SubscriptionsURL,
			ClientID:         s.ClientID,
			HTTPClient:       m.cfg.HTTPClient,
			KeepaliveGrace:   m.cfg.KeepaliveGrace,
			InitialBackoff:   m.cfg.InitialBackoff,
			MaxBackoff:       m.cfg.MaxBackoff,
			Subscriptions:    subs,
			Token: func(ctx context.Context, forceRefresh bool) (string, error) {
				if forceRefresh {
					return m.auth.RefreshToken(ctx)
				}
				return m.auth.AccessToken(ctx)
			},
			OnNotification: m.handleNotification,
			OnStatus: func(cs twitch.ConnectionStatus) {
				m.mu.Lock()
				if m.gen != gen {
					m.mu.Unlock()
					return
				}
				st := Status{
					State:          string(cs.State),
					Channel:        s.Login,
					ReconnectCount: cs.ReconnectCount,
					LastError:      sanitizeError(cs.LastError),
				}
				if cs.State == twitch.StateDisconnected {
					st.Channel = ""
				}
				m.status = st
				m.mu.Unlock()
				_ = PublishStatus(m.bus, st)
			},
		})
	}()
}

func (m *liveManager) handleNotification(n twitch.Notification) {
	switch n.SubscriptionType {
	case "channel.chat.message":
		msg, err := mapTwitchChatMessage(n.Event, n.Timestamp)
		if err != nil {
			return
		}
		_ = Publish(m.bus, msg)
	case "channel.chat.message_delete":
		var ev struct {
			MessageID string `json:"message_id"`
		}
		if json.Unmarshal(n.Event, &ev) == nil && ev.MessageID != "" {
			_ = PublishDelete(m.bus, ev.MessageID)
		}
	case "channel.chat.clear_user_messages":
		var ev struct {
			TargetUserLogin string `json:"target_user_login"`
		}
		if json.Unmarshal(n.Event, &ev) == nil && ev.TargetUserLogin != "" {
			_ = PublishDeleteUser(m.bus, strings.ToLower(ev.TargetUserLogin))
		}
	case "channel.chat.clear":
		PublishClear(m.bus)
	}
}

type twitchChatEvent struct {
	ChatterUserLogin string `json:"chatter_user_login"`
	ChatterUserName  string `json:"chatter_user_name"`
	MessageID        string `json:"message_id"`
	Color            string `json:"color"`
	Badges           []struct {
		SetID string `json:"set_id"`
	} `json:"badges"`
	Message struct {
		Text      string `json:"text"`
		Fragments []struct {
			Type  string `json:"type"`
			Text  string `json:"text"`
			Emote *struct {
				ID string `json:"id"`
			} `json:"emote"`
		} `json:"fragments"`
	} `json:"message"`
	Reply *struct {
		ParentMessageID   string `json:"parent_message_id"`
		ParentUserLogin   string `json:"parent_user_login"`
		ParentUserName    string `json:"parent_user_name"`
		ParentMessageBody string `json:"parent_message_body"`
	} `json:"reply"`
}

func mapTwitchChatMessage(raw json.RawMessage, metaTimestamp string) (Message, error) {
	var ev twitchChatEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return Message{}, err
	}
	if ev.MessageID == "" {
		return Message{}, fmt.Errorf("missing message_id")
	}
	author := ev.ChatterUserName
	if author == "" {
		author = ev.ChatterUserLogin
	}
	color := ""
	if hexColor.MatchString(ev.Color) {
		color = ev.Color
	}
	var badges []string
	for _, b := range ev.Badges {
		if b.SetID != "" {
			badges = append(badges, b.SetID)
		}
	}
	text := ev.Message.Text
	var emotes []Emote
	cursor := 0
	for _, frag := range ev.Message.Fragments {
		n := utf8.RuneCountInString(frag.Text)
		if frag.Type == "emote" && frag.Emote != nil && safeEmoteID.MatchString(frag.Emote.ID) {
			emotes = append(emotes, Emote{
				ID:    frag.Emote.ID,
				Name:  frag.Text,
				URL:   "https://static-cdn.jtvnw.net/emoticons/v2/" + frag.Emote.ID + "/default/dark/2.0",
				Start: cursor,
				End:   cursor + n,
			})
		}
		cursor += n
	}

	kind := "chat"
	if strings.HasPrefix(text, actionPrefix) && strings.HasSuffix(text, actionSuffix) && len(text) > len(actionPrefix)+len(actionSuffix) {
		kind = "action"
		trimmed := strings.TrimSuffix(strings.TrimPrefix(text, actionPrefix), actionSuffix)
		prefixRunes := utf8.RuneCountInString(actionPrefix)
		trimmedRunes := utf8.RuneCountInString(trimmed)
		adjusted := emotes[:0]
		for _, em := range emotes {
			start := em.Start - prefixRunes
			end := em.End - prefixRunes
			if start >= 0 && end <= trimmedRunes {
				em.Start = start
				em.End = end
				adjusted = append(adjusted, em)
			}
		}
		emotes = adjusted
		text = trimmed
	}

	var reply *Reply
	if ev.Reply != nil && ev.Reply.ParentMessageID != "" {
		replyAuthor := ev.Reply.ParentUserName
		if replyAuthor == "" {
			replyAuthor = ev.Reply.ParentUserLogin
		}
		reply = &Reply{
			MessageID: ev.Reply.ParentMessageID,
			Author:    replyAuthor,
			Text:      ev.Reply.ParentMessageBody,
		}
	}

	ts := time.Now().UTC().Format(time.RFC3339)
	if parsed, err := time.Parse(time.RFC3339Nano, metaTimestamp); err == nil {
		ts = parsed.UTC().Format(time.RFC3339)
	}
	return Message{
		ID:        ev.MessageID,
		Source:    "twitch",
		Author:    author,
		Login:     strings.ToLower(ev.ChatterUserLogin),
		Color:     color,
		Badges:    badges,
		Text:      text,
		Emotes:    emotes,
		ReplyTo:   reply,
		Timestamp: ts,
		Kind:      kind,
	}, nil
}

func sanitizeError(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) > maxStatusErrLen {
		r := []rune(s)
		return string(r[:maxStatusErrLen])
	}
	return s
}
