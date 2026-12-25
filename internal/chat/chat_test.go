package chat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
)

func TestDemoDefaultPublishesStructuredMessage(t *testing.T) {
	var bus events.Bus
	sub, stop := bus.Subscribe()
	defer stop()
	mux := http.NewServeMux()
	Register(mux, &bus)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/demo", nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	event := <-sub
	if event.Topic != "chat" {
		t.Fatalf("topic = %q, want chat", event.Topic)
	}
	var msg Message
	if err := json.Unmarshal([]byte(event.Data), &msg); err != nil {
		t.Fatalf("invalid json: %v (%q)", err, event.Data)
	}
	if !strings.HasPrefix(msg.ID, "demo-") || msg.Source != "demo" || msg.Author != defaultAuthor || msg.Color != defaultColor || msg.Text != defaultText || msg.Kind != defaultKind {
		t.Fatalf("unexpected message: %+v", msg)
	}
	if _, err := time.Parse(time.RFC3339, msg.Timestamp); err != nil {
		t.Fatalf("invalid timestamp %q: %v", msg.Timestamp, err)
	}
}

func TestDemoCustomPayloadSupportsMultilineAndMarkupText(t *testing.T) {
	var bus events.Bus
	sub, stop := bus.Subscribe()
	defer stop()
	mux := http.NewServeMux()
	Register(mux, &bus)

	body := `{"author":"Alice","color":"#FF9900","kind":"action","text":"line 1\n<b>bold</b><script>alert(1)</script>"}`
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/demo", strings.NewReader(body)))
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	event := <-sub
	var msg Message
	if err := json.Unmarshal([]byte(event.Data), &msg); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	wantText := "line 1\n<b>bold</b><script>alert(1)</script>"
	if msg.Author != "Alice" || msg.Color != "#FF9900" || msg.Kind != "action" || msg.Text != wantText {
		t.Fatalf("unexpected message: %+v", msg)
	}
}

func TestDemoRejectsInvalidPayloads(t *testing.T) {
	var bus events.Bus
	mux := http.NewServeMux()
	Register(mux, &bus)

	cases := []struct {
		name string
		body string
	}{
		{"unknown field", `{"extra":true}`},
		{"trailing json", `{} {}`},
		{"oversized body", `{"text":"` + strings.Repeat("a", maxDemoBytes) + `"}`},
		{"bad color", `{"color":"red"}`},
		{"css injection color", `{"color":"#fff;background:url(x)"}`},
		{"bad kind", `{"kind":"whisper"}`},
		{"author too long", `{"author":"` + strings.Repeat("я", maxAuthorLen+1) + `"}`},
		{"author control char", `{"author":"bad\nname"}`},
		{"author delete char", "{\"author\":\"bad\\u007fname\"}"},
		{"whitespace only text", `{"text":"   \n\t  "}`},
		{"text too long", `{"text":"` + strings.Repeat("э", maxTextLen+1) + `"}`},
		{"text nul byte", "{\"text\":\"hi\\u0000bye\"}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/demo", strings.NewReader(tc.body)))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body: %s)", w.Code, w.Body.String())
			}
		})
	}
}
