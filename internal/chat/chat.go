package chat

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
)

const (
	defaultAuthor = "Demo"
	defaultColor  = "#abf2d0"
	defaultKind   = "chat"
	defaultText   = "Привет, чат! Оверлей работает 👋"
	maxDemoBytes  = 4096
	maxAuthorLen  = 40
	maxTextLen    = 500
)

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

type Emote struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	URL   string `json:"url"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

type Reply struct {
	MessageID string `json:"messageId"`
	Author    string `json:"author"`
	Text      string `json:"text,omitempty"`
}

type Message struct {
	ID        string   `json:"id"`
	Source    string   `json:"source"`
	Author    string   `json:"author"`
	Login     string   `json:"login,omitempty"`
	Color     string   `json:"color,omitempty"`
	Badges    []string `json:"badges,omitempty"`
	Text      string   `json:"text"`
	Emotes    []Emote  `json:"emotes,omitempty"`
	ReplyTo   *Reply   `json:"replyTo,omitempty"`
	Timestamp string   `json:"timestamp"`
	Kind      string   `json:"kind"`
}

type demoRequest struct {
	Author string `json:"author"`
	Color  string `json:"color"`
	Text   string `json:"text"`
	Kind   string `json:"kind"`
}

type DeleteEvent struct {
	MessageID string `json:"messageId,omitempty"`
	Login     string `json:"login,omitempty"`
}

type Status struct {
	State          string `json:"state"`
	Channel        string `json:"channel,omitempty"`
	ReconnectCount int    `json:"reconnectCount"`
	LastError      string `json:"lastError,omitempty"`
}

// Publish marshals a structured chat message and broadcasts it on the "chat" topic.
func Publish(bus *events.Bus, msg Message) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	bus.Publish(events.Event{Topic: "chat", Data: string(data)})
	return nil
}

func PublishDelete(bus *events.Bus, messageID string) error {
	data, err := json.Marshal(DeleteEvent{MessageID: messageID})
	if err != nil {
		return err
	}
	bus.Publish(events.Event{Topic: "chat.delete", Data: string(data)})
	return nil
}

func PublishDeleteUser(bus *events.Bus, login string) error {
	data, err := json.Marshal(DeleteEvent{Login: login})
	if err != nil {
		return err
	}
	bus.Publish(events.Event{Topic: "chat.delete", Data: string(data)})
	return nil
}

func PublishClear(bus *events.Bus) {
	bus.Publish(events.Event{Topic: "chat.clear", Data: "{}"})
}

func PublishStatus(bus *events.Bus, st Status) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	bus.Publish(events.Event{Topic: "chat.status", Data: string(data)})
	return nil
}

func Register(mux *http.ServeMux, bus *events.Bus) {
	mux.HandleFunc("POST /demo", func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var req demoRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxDemoBytes))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			http.Error(w, "Invalid demo message", http.StatusBadRequest)
			return
		} else if err == nil {
			var extra any
			if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
				http.Error(w, "Invalid demo message", http.StatusBadRequest)
				return
			}
		}
		msg, err := buildDemoMessage(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := Publish(bus, msg); err != nil {
			http.Error(w, "Could not publish demo message", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func buildDemoMessage(req demoRequest) (Message, error) {
	author := strings.TrimSpace(req.Author)
	if author == "" {
		author = defaultAuthor
	}
	if utf8.RuneCountInString(author) > maxAuthorLen || hasControlChar(author) {
		return Message{}, errors.New("Invalid demo author")
	}
	color := strings.TrimSpace(req.Color)
	if color == "" {
		color = defaultColor
	}
	if !hexColor.MatchString(color) {
		return Message{}, errors.New("Invalid demo color")
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = defaultKind
	}
	switch kind {
	case "chat", "action", "system":
	default:
		return Message{}, errors.New("Invalid demo kind")
	}
	text := req.Text
	if text == "" {
		text = defaultText
	} else if strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > maxTextLen || strings.ContainsRune(text, '\x00') {
		return Message{}, errors.New("Invalid demo text")
	}
	return Message{
		ID:        "demo-" + rand.Text(),
		Source:    "demo",
		Author:    author,
		Color:     color,
		Text:      text,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Kind:      kind,
	}, nil
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
