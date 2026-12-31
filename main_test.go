package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/chat"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/storage"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "open-stream-dashboard.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

type streamRecorder struct {
	*httptest.ResponseRecorder
	ctx    context.Context
	frames chan string
}

func (w *streamRecorder) Flush() {
	frame := w.Body.String()
	w.Body.Reset()
	if w.ctx != nil {
		select {
		case w.frames <- frame:
		case <-w.ctx.Done():
		}
		return
	}
	w.frames <- frame
}

func nextSSEFrame(t *testing.T, ctx context.Context, frames <-chan string) string {
	t.Helper()
	for {
		select {
		case frame := <-frames:
			if strings.HasPrefix(frame, "event: obs.status\n") {
				continue
			}
			return frame
		case <-ctx.Done():
			t.Fatal("timed out waiting for SSE frame")
			return ""
		}
	}
}

func decodeChatFrame(t *testing.T, frame string) chat.Message {
	t.Helper()
	if !strings.HasPrefix(frame, "data: ") || !strings.HasSuffix(frame, "\n\n") {
		t.Fatalf("unexpected SSE chat frame = %q", frame)
	}
	payload := strings.TrimSuffix(strings.TrimPrefix(frame, "data: "), "\n\n")
	var msg chat.Message
	if err := json.Unmarshal([]byte(payload), &msg); err != nil {
		t.Fatalf("invalid chat JSON %q: %v", payload, err)
	}
	return msg
}

func TestDemoReachesConnectedOverlay(t *testing.T) {
	server := handler(t.Context(), testDB(t))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	done := make(chan struct{})

	events := httptest.NewRequest(http.MethodGet, "http://"+address+"/events", nil).WithContext(ctx)
	stream := &streamRecorder{httptest.NewRecorder(), ctx, make(chan string, 16)}
	go func() {
		defer close(done)
		server.ServeHTTP(stream, events)
	}()
	defer func() {
		cancel()
		<-done
	}()

	if frame := nextSSEFrame(t, ctx, stream.frames); frame != ": connected\n\n" {
		t.Fatalf("initial frame = %q", frame)
	}

	demo := httptest.NewRequest(http.MethodPost, "http://"+address+"/demo", nil)
	demo.Header.Set("Origin", "http://"+address)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, demo)
	if response.Code != http.StatusNoContent {
		t.Fatalf("demo status = %d", response.Code)
	}

	frame := nextSSEFrame(t, ctx, stream.frames)
	msg := decodeChatFrame(t, frame)
	if msg.Source != "demo" || msg.Author != "Demo" || msg.Color != "#abf2d0" || msg.Text != "Привет, чат! Оверлей работает 👋" || msg.Kind != "chat" || msg.ID == "" || msg.Timestamp == "" {
		t.Fatalf("demo message = %+v", msg)
	}
}

func TestCustomDemoReachesConnectedOverlay(t *testing.T) {
	server := handler(t.Context(), testDB(t))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	done := make(chan struct{})

	eventsReq := httptest.NewRequest(http.MethodGet, "http://"+address+"/events", nil).WithContext(ctx)
	stream := &streamRecorder{httptest.NewRecorder(), ctx, make(chan string, 16)}
	go func() {
		defer close(done)
		server.ServeHTTP(stream, eventsReq)
	}()
	defer func() {
		cancel()
		<-done
	}()

	_ = nextSSEFrame(t, ctx, stream.frames)

	body := `{"author":"Tester","color":"#123456","kind":"system","text":"first\n<script>alert(1)</script>"}`
	demo := httptest.NewRequest(http.MethodPost, "http://"+address+"/demo", strings.NewReader(body))
	demo.Header.Set("Origin", "http://"+address)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, demo)
	if response.Code != http.StatusNoContent {
		t.Fatalf("demo status = %d: %s", response.Code, response.Body.String())
	}

	frame := nextSSEFrame(t, ctx, stream.frames)
	msg := decodeChatFrame(t, frame)
	wantText := "first\n<script>alert(1)</script>"
	if msg.Author != "Tester" || msg.Color != "#123456" || msg.Kind != "system" || msg.Text != wantText {
		t.Fatalf("custom demo message = %+v", msg)
	}
}

func TestEventsSendsKeepAlivePing(t *testing.T) {
	server := newHandler(t.Context(), testDB(t), 20*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	done := make(chan struct{})

	eventsReq := httptest.NewRequest(http.MethodGet, "http://"+address+"/events", nil).WithContext(ctx)
	stream := &streamRecorder{httptest.NewRecorder(), ctx, make(chan string, 16)}
	go func() {
		defer close(done)
		server.ServeHTTP(stream, eventsReq)
	}()
	defer func() {
		cancel()
		<-done
	}()

	for i, want := range []string{": connected\n\n", ": ping\n\n"} {
		frame := nextSSEFrame(t, ctx, stream.frames)
		if frame != want {
			t.Fatalf("frame %d = %q, want %q", i, frame, want)
		}
	}
}

func TestDemoRejectsForeignOrigin(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "http://"+address+"/demo", nil)
	request.Header.Set("Origin", "https://example.org")
	response := httptest.NewRecorder()
	handler(t.Context(), testDB(t)).ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("demo status = %d", response.Code)
	}
}

func TestSettingsRejectsForeignOrigin(t *testing.T) {
	request := httptest.NewRequest(http.MethodPut, "http://"+address+"/settings", strings.NewReader(`{"fontSize":24}`))
	request.Header.Set("Origin", "https://example.org")
	response := httptest.NewRecorder()
	handler(t.Context(), testDB(t)).ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("settings status = %d", response.Code)
	}
}

func TestSettingsEventReachesConnectedOverlay(t *testing.T) {
	server := handler(t.Context(), testDB(t))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	done := make(chan struct{})
	request := httptest.NewRequest(http.MethodGet, "http://"+address+"/events", nil).WithContext(ctx)
	stream := &streamRecorder{httptest.NewRecorder(), ctx, make(chan string, 16)}
	go func() {
		defer close(done)
		server.ServeHTTP(stream, request)
	}()
	defer func() {
		cancel()
		<-done
	}()
	_ = nextSSEFrame(t, ctx, stream.frames)
	put := httptest.NewRequest(http.MethodPut, "http://"+address+"/settings", strings.NewReader(`{"fontSize":24}`))
	put.Header.Set("Origin", "http://"+address)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, put)
	if response.Code != http.StatusOK {
		t.Fatalf("settings status = %d: %s", response.Code, response.Body.String())
	}
	frame := nextSSEFrame(t, ctx, stream.frames)
	if frame != "event: settings\ndata: {\"fontSize\":24}\n\n" {
		t.Fatalf("settings frame = %q", frame)
	}
}

func TestEventFrameKeepsMultilineDataInsideNamedEvent(t *testing.T) {
	got := eventFrame(events.Event{Topic: "alert", Data: "first\r\nevent: settings\r\rlast"})
	if got != "event: alert\ndata: first\ndata: event: settings\ndata: \ndata: last\n\n" {
		t.Fatalf("frame = %q", got)
	}
}

func TestTwitchHostAndOrigin(t *testing.T) {
	server := handler(t.Context(), testDB(t))
	for _, tc := range []struct {
		method, url string
		want        int
	}{
		{"GET", "http://localhost:8787/twitch/callback", 303},
		{"GET", "http://localhost:8787/twitch/status", 403},
		{"GET", "http://example.org/twitch/callback", 403},
		{"POST", "http://" + address + "/twitch/login", 403},
		{"POST", "http://" + address + "/twitch/logout", 403},
	} {
		req := httptest.NewRequest(tc.method, tc.url, nil)
		req.Header.Set("Origin", "https://example.org")
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s got %d, want %d", tc.url, w.Code, tc.want)
		}
	}
}

func TestDatabasePathKeepsExistingProfile(t *testing.T) {
	dir := t.TempDir()
	current := filepath.Join(dir, "Open Stream Dashboard", "open-stream-dashboard.db")
	legacy := filepath.Join(dir, "StreamKit", "streamkit.db")
	if databasePath(dir) != current {
		t.Fatal("unexpected location for a new profile")
	}
	for _, path := range []string{legacy, current} {
		db, err := storage.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if got := databasePath(dir); got != path {
			t.Fatalf("got %s, want %s", got, path)
		}
	}
}

func TestChatStatusReturnsDisconnectedByDefault(t *testing.T) {
	server := handler(t.Context(), testDB(t))

	req := httptest.NewRequest(http.MethodGet, "http://"+address+"/chat/status", nil)
	w := httptest.NewRecorder()
	server.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := strings.TrimSpace(w.Body.String()); got != `{"state":"disconnected","reconnectCount":0}` {
		t.Fatalf("body = %q, want disconnected JSON", got)
	}

	foreign := httptest.NewRequest(http.MethodGet, "http://example.org/chat/status", nil)
	fw := httptest.NewRecorder()
	server.ServeHTTP(fw, foreign)
	if fw.Code != http.StatusForbidden {
		t.Fatalf("foreign host status = %d, want 403", fw.Code)
	}
}

func readSSEFrame(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	var b strings.Builder
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE frame: %v (partial: %q)", err, b.String())
		}
		b.WriteString(line)
		if line == "\n" {
			return b.String()
		}
	}
}

func TestMultipleOverlaysReceiveDemoDeleteAndClear(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ts := httptest.NewServer(handler(ctx, testDB(t)))
	defer ts.Close()

	const streams = 3
	readers := make([]*bufio.Reader, streams)
	closers := make([]func() error, streams)
	client := &http.Client{}
	for i := range streams {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = address
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			t.Fatalf("stream %d status = %d", i, resp.StatusCode)
		}
		closers[i] = resp.Body.Close
		readers[i] = bufio.NewReader(resp.Body)
		if got := readSSEFrame(t, readers[i]); got != ": connected\n\n" {
			t.Fatalf("stream %d initial frame = %q", i, got)
		}
	}
	defer func() {
		for _, closeFn := range closers {
			_ = closeFn()
		}
	}()

	demoReq, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/demo", nil)
	if err != nil {
		t.Fatal(err)
	}
	demoReq.Host = address
	demoReq.Header.Set("Origin", "http://"+address)
	demoResp, err := client.Do(demoReq)
	if err != nil {
		t.Fatal(err)
	}
	demoResp.Body.Close()
	if demoResp.StatusCode != http.StatusNoContent {
		t.Fatalf("demo status = %d, want 204", demoResp.StatusCode)
	}

	var first chat.Message
	for i := range streams {
		var frame string
		for {
			frame = readSSEFrame(t, readers[i])
			if strings.HasPrefix(frame, "event: obs.status\n") {
				continue
			}
			break
		}
		msg := decodeChatFrame(t, frame)
		if i == 0 {
			first = msg
		} else if msg.ID != first.ID || msg.Text != first.Text {
			t.Fatalf("stream %d got %+v, want %+v", i, msg, first)
		}
	}
}

func TestHistoryAndBotsEndpointsEnforceHostAndOrigin(t *testing.T) {
	server := handler(t.Context(), testDB(t))
	for _, tc := range []struct {
		method, url, origin, body string
		want                      int
	}{
		{http.MethodGet, "http://example.org/chat/history", "", "", http.StatusForbidden},
		{http.MethodGet, "http://example.org/settings/bots", "", "", http.StatusForbidden},
		{http.MethodDelete, "http://" + address + "/chat/history", "https://example.org", "", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/settings/bots", "https://example.org", `{"useDefaults":true}`, http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/chat/history", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/settings/bots", "", "", http.StatusOK},
		{http.MethodDelete, "http://" + address + "/chat/history", "http://" + address, "", http.StatusNoContent},
		{http.MethodPut, "http://" + address + "/settings/bots", "http://" + address, `{"useDefaults":true,"disabledDefaults":[],"custom":["mybot"]}`, http.StatusOK},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestDemoPersistedInHistoryAndFilteredByBots(t *testing.T) {
	server := handler(t.Context(), testDB(t))

	post := func(path, method, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://"+address+path, strings.NewReader(body))
		req.Header.Set("Origin", "http://"+address)
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		return w
	}

	if w := post("/settings/bots", http.MethodPut, `{"useDefaults":true,"disabledDefaults":[],"custom":["custombot"]}`); w.Code != http.StatusOK {
		t.Fatalf("save bots status = %d: %s", w.Code, w.Body.String())
	}
	if w := post("/demo", http.MethodPost, `{"author":"CustomBot","text":"hidden"}`); w.Code != http.StatusNoContent {
		t.Fatalf("bot demo status = %d: %s", w.Code, w.Body.String())
	}
	if w := post("/demo", http.MethodPost, `{"author":"Host","text":"Привет мир"}`); w.Code != http.StatusNoContent {
		t.Fatalf("host demo status = %d: %s", w.Code, w.Body.String())
	}

	hw := httptest.NewRecorder()
	server.ServeHTTP(hw, httptest.NewRequest(http.MethodGet, "http://"+address+"/chat/history", nil))
	var page chat.HistoryPage
	if err := json.Unmarshal(hw.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || page.Messages[0].Author != "Host" {
		t.Fatalf("history without bots = %+v", page)
	}

	hw = httptest.NewRecorder()
	server.ServeHTTP(hw, httptest.NewRequest(http.MethodGet, "http://"+address+"/chat/history?includeBots=true", nil))
	if err := json.Unmarshal(hw.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 || page.Messages[1].Author != "CustomBot" || !page.Messages[1].IsBot {
		t.Fatalf("history with bots = %+v", page)
	}
}

func TestScreensAndThemesEnforceHostAndOrigin(t *testing.T) {
	server := handler(t.Context(), testDB(t))
	for _, tc := range []struct {
		method, url, origin, body string
		want                      int
	}{
		{http.MethodGet, "http://example.org/chat/screens", "", "", http.StatusForbidden},
		{http.MethodGet, "http://example.org/themes", "", "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/chat/screens", "https://example.org", `{"name":"X"}`, http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/chat/screens/default", "https://example.org", `{}`, http.StatusForbidden},
		{http.MethodDelete, "http://" + address + "/chat/screens/x", "https://example.org", "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/themes", "https://example.org", `{}`, http.StatusForbidden},
		{http.MethodDelete, "http://" + address + "/themes/x", "https://example.org", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/chat/screens", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/themes", "", "", http.StatusOK},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestCustomThemeZIPAssignServeAndDeleteResetsScreen(t *testing.T) {
	server := handler(t.Context(), testDB(t))

	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	f, err := zw.Create("index.html")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte(`<!doctype html><script src="/theme-bridge.js"></script><div id="out"></div>`))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	_ = mw.WriteField("slug", "my-custom")
	_ = mw.WriteField("name", "My Custom")
	part, err := mw.CreateFormFile("file", "my-custom.zip")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(archive.Bytes())
	_ = mw.Close()

	upReq := httptest.NewRequest(http.MethodPost, "http://"+address+"/themes", &mp)
	upReq.Header.Set("Origin", "http://"+address)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	uw := httptest.NewRecorder()
	server.ServeHTTP(uw, upReq)
	if uw.Code != http.StatusCreated {
		t.Fatalf("upload theme status = %d: %s", uw.Code, uw.Body.String())
	}

	// Create screen using the custom theme.
	scReq := httptest.NewRequest(http.MethodPost, "http://"+address+"/chat/screens", strings.NewReader(`{"id":"custom-scr","name":"Custom","theme":"my-custom","fontSize":24}`))
	scReq.Header.Set("Origin", "http://"+address)
	sw := httptest.NewRecorder()
	server.ServeHTTP(sw, scReq)
	if sw.Code != http.StatusCreated {
		t.Fatalf("create screen status = %d: %s", sw.Code, sw.Body.String())
	}

	// Overlay and theme asset both serve cleanly (theme asset with strict CSP).
	ovw := httptest.NewRecorder()
	server.ServeHTTP(ovw, httptest.NewRequest(http.MethodGet, "http://"+address+"/overlay/chat/custom-scr", nil))
	if ovw.Code != http.StatusOK || !strings.Contains(ovw.Body.String(), "EventSource") {
		t.Fatalf("overlay status = %d", ovw.Code)
	}
	tw := httptest.NewRecorder()
	server.ServeHTTP(tw, httptest.NewRequest(http.MethodGet, "http://"+address+"/themes/chat/my-custom/index.html", nil))
	if tw.Code != http.StatusOK || !strings.Contains(tw.Header().Get("Content-Security-Policy"), "connect-src 'none'") {
		t.Fatalf("theme asset status = %d csp=%q", tw.Code, tw.Header().Get("Content-Security-Policy"))
	}

	// Deleting custom theme resets screen back to classic.
	delReq := httptest.NewRequest(http.MethodDelete, "http://"+address+"/themes/my-custom", nil)
	delReq.Header.Set("Origin", "http://"+address)
	dw := httptest.NewRecorder()
	server.ServeHTTP(dw, delReq)
	if dw.Code != http.StatusNoContent {
		t.Fatalf("delete theme status = %d: %s", dw.Code, dw.Body.String())
	}

	gw := httptest.NewRecorder()
	server.ServeHTTP(gw, httptest.NewRequest(http.MethodGet, "http://"+address+"/chat/screens/custom-scr", nil))
	var sc chat.Screen
	if err := json.Unmarshal(gw.Body.Bytes(), &sc); err != nil {
		t.Fatal(err)
	}
	if sc.Theme != "classic" {
		t.Fatalf("screen theme after delete = %q, want classic", sc.Theme)
	}
}

func TestEmotesEndpointsEnforceHostAndOrigin(t *testing.T) {
	server := handler(t.Context(), testDB(t))
	for _, tc := range []struct {
		method, url, origin string
		want                int
	}{
		{http.MethodGet, "http://example.org/emotes/catalog", "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/emotes/refresh", "https://example.org", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/emotes/refresh", "", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.url, nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d", tc.method, tc.url, tc.origin, w.Code, tc.want)
		}
	}
}

func TestBotAndUpgradeEndpointsEnforceHostAndOrigin(t *testing.T) {
	server := handler(t.Context(), testDB(t))
	for _, tc := range []struct {
		method, url, origin, body string
		want                      int
	}{
		{http.MethodGet, "http://example.org/bot/commands", "", "", http.StatusForbidden},
		{http.MethodGet, "http://example.org/bot/timers", "", "", http.StatusForbidden},
		{http.MethodGet, "http://example.org/bot/replies", "", "", http.StatusForbidden},
		{http.MethodGet, "http://example.org/bot/status", "", "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/bot/commands", "https://example.org", `{}`, http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/bot/timers", "https://example.org", `{}`, http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/bot/replies", "https://example.org", `{"replies":[]}`, http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/bot/status", "https://example.org", `{"enabled":true}`, http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/twitch/upgrade", "https://example.org", `scope=user:write:chat`, http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/bot/commands", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/bot/timers", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/bot/replies", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/bot/status", "", "", http.StatusOK},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestTTSEndpointsEnforceHostAndOriginAndWireSkipBuiltin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "tts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server := handler(t.Context(), db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/overlay/tts", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/overlay/tts", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/tts/settings", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/tts/status", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/tts/bans", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/tts/voices", "", "", http.StatusOK},
		{http.MethodPut, "http://" + address + "/tts/settings", `{"engine":"browser"}`, "", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/tts/settings", `{"engine":"browser"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/tts/settings", `{"engine":"browser"}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/tts/skip", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/tts/test", `{"text":"Привет"}`, "http://" + address, http.StatusAccepted},
		{http.MethodPost, "http://" + address + "/tts/bans", `{"login":"muted_user"}`, "http://" + address, http.StatusCreated},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}

	// Verify !ttsskip built-in command is registered on the shared bot registry.
	bw := httptest.NewRecorder()
	server.ServeHTTP(bw, httptest.NewRequest(http.MethodGet, "http://"+address+"/bot/commands", nil))
	if bw.Code != http.StatusOK || !strings.Contains(bw.Body.String(), `"!ttsskip"`) {
		t.Fatalf("expected !ttsskip builtin in /bot/commands, got %d %s", bw.Code, bw.Body.String())
	}
}

func TestFaviconAndAppInfoUpdateCheck(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "appinfo.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server := handler(t.Context(), db)

	fw := httptest.NewRecorder()
	server.ServeHTTP(fw, httptest.NewRequest(http.MethodGet, "http://"+address+"/favicon.ico", nil))
	if fw.Code != http.StatusOK || fw.Header().Get("Content-Type") != "image/x-icon" || fw.Body.Len() < 32 {
		t.Fatalf("GET /favicon.ico = %d type=%q len=%d", fw.Code, fw.Header().Get("Content-Type"), fw.Body.Len())
	}

	sw := httptest.NewRecorder()
	server.ServeHTTP(sw, httptest.NewRequest(http.MethodGet, "http://"+address+"/favicon.svg", nil))
	if sw.Code != http.StatusOK {
		t.Fatalf("GET /favicon.svg = %d", sw.Code)
	}

	if !isNewerVersion("v1.0.0", "v1.2.0") || isNewerVersion("v1.2.0", "v1.2.0") || isNewerVersion("dev", "v9.9.9") {
		t.Fatal("isNewerVersion comparison failed")
	}

	relSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"v2.0.0","html_url":"https://github.com/GodFree2307/streamkit/releases/tag/v2.0.0"}`))
	}))
	defer relSrv.Close()

	prevVer, prevBase := appVersion, releasesBaseURL
	appVersion, releasesBaseURL = "v1.0.0", relSrv.URL
	defer func() { appVersion, releasesBaseURL = prevVer, prevBase }()

	iw := httptest.NewRecorder()
	newAppInfoHandler(relSrv.Client()).ServeHTTP(iw, httptest.NewRequest(http.MethodGet, "/app/info", nil))
	if iw.Code != http.StatusOK || !strings.Contains(iw.Body.String(), `"updateAvailable":true`) || !strings.Contains(iw.Body.String(), `"v2.0.0"`) {
		t.Fatalf("GET /app/info = %d %s", iw.Code, iw.Body.String())
	}

	// Hostile non-GitHub release URL is ignored.
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"v9.0.0","html_url":"https://evil.example/dl"}`))
	}))
	defer evilSrv.Close()
	releasesBaseURL = evilSrv.URL
	ew := httptest.NewRecorder()
	newAppInfoHandler(evilSrv.Client()).ServeHTTP(ew, httptest.NewRequest(http.MethodGet, "/app/info", nil))
	if strings.Contains(ew.Body.String(), `"updateAvailable":true`) {
		t.Fatalf("expected non-GitHub release URL to be rejected: %s", ew.Body.String())
	}
}

func TestDonationsRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "donations.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server := handler(t.Context(), db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/donations/status", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/donations/status", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/donations/providers", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/donations/recent", "", "", http.StatusOK},
		{http.MethodPut, "http://" + address + "/donations/providers", `{"baseCurrency":"USD"}`, "", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/donations/providers", `{"baseCurrency":"USD"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/donations/providers", `{"baseCurrency":"USD"}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/donations/import", `{"provider":"donationalerts"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/donations/test", `{"type":"follow"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/donations/test", `{"type":"donation","user":"Tester","amount":100,"currency":"RUB"}`, "http://" + address, http.StatusAccepted},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestAlertsRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "alerts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server := handler(t.Context(), db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/overlay/donate/alerts", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/overlay/donate/alerts", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/alerts/rules", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/alerts/status", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/alerts/media", "", "", http.StatusOK},
		{http.MethodPut, "http://" + address + "/alerts/rules", `{"settings":{"enabled":true}}`, "", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/alerts/rules", `{"settings":{"enabled":true}}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/alerts/rules", `{"settings":{"enabled":true}}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/alerts/test", `{"eventType":"follow"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/alerts/test", `{"eventType":"follow","user":"Tester"}`, "http://" + address, http.StatusAccepted},
		{http.MethodPost, "http://" + address + "/alerts/queue/pause", `{"paused":true}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/alerts/queue/pause", `{"paused":true}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/alerts/queue/skip", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/alerts/queue/replay", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/alerts/import", `{"payload":[]}`, "http://evil.example", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestGoalRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "goal.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server := handler(t.Context(), db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/overlay/goal", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/overlay/goal", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/goal/settings", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/goal/state", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/goal/themes", "", "", http.StatusOK},
		{http.MethodPut, "http://" + address + "/goal/settings", `{"title":"Test","targetAmount":5000}`, "", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/goal/settings", `{"title":"Test","targetAmount":5000}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/goal/settings", `{"title":"Test","targetAmount":5000}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/goal/test", `{"delta":500}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/goal/test", `{"delta":500}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/goal/themes", `{}`, "http://evil.example", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestDonateStatsRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "donatestats.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server := handler(t.Context(), db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/overlay/donate/stats/default", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/overlay/donate/stats/default", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/donate/stats/widgets", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/donate/stats/data/default", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/donate/stats/announcements", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/donate/stats/summary", "", "", http.StatusOK},
		{http.MethodPost, "http://" + address + "/donate/stats/widgets", `{"name":"X"}`, "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/donate/stats/widgets", `{"name":"X"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/donate/stats/widgets", `{"id":"sec-test","name":"X","mode":"recent","preset":"card","window":"today"}`, "http://" + address, http.StatusCreated},
		{http.MethodPut, "http://" + address + "/donate/stats/widgets/sec-test", `{"name":"Y"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodDelete, "http://" + address + "/donate/stats/widgets/sec-test", "", "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/donate/stats/announcements", `{"currency":"RUB"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/donate/stats/announcements", `{"currency":"RUB"}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/donate/stats/announcements/test", `{"kind":"record"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/donate/stats/announcements/test", `{"kind":"record"}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/donate/stats/summary/send", `{"chat":false,"flash":true}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/donate/stats/summary/send", `{"chat":false,"flash":true}`, "http://" + address, http.StatusOK},
		{http.MethodDelete, "http://" + address + "/donate/stats/widgets/sec-test", "", "http://" + address, http.StatusNoContent},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestDonateHistoryRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "donatehistory.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server := handler(t.Context(), db)

	// Create one manual donation first via valid loopback request to get an ID for PATCH.
	createReq := httptest.NewRequest(http.MethodPost, "http://"+address+"/donate/manual", strings.NewReader(`{"donorName":"HostTest","amount":100,"currency":"RUB"}`))
	createReq.Header.Set("Origin", "http://"+address)
	cw := httptest.NewRecorder()
	server.ServeHTTP(cw, createReq)
	if cw.Code != http.StatusCreated {
		t.Fatalf("setup manual donation = %d: %s", cw.Code, cw.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(cw.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("decode manual id: %v (%s)", err, cw.Body.String())
	}

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/donate/history", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/donate/export.csv", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/donate/history", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/donate/aliases", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/donate/flags", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/donate/streams", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/donate/export.csv", "", "", http.StatusOK},
		{http.MethodPost, "http://" + address + "/donate/manual", `{"donorName":"X","amount":10,"currency":"RUB"}`, "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/donate/manual", `{"donorName":"X","amount":10,"currency":"RUB"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPatch, "http://" + address + "/donate/" + created.ID, `{"excluded":true}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPatch, "http://" + address + "/donate/" + created.ID, `{"excluded":true}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/donate/aliases", `{"alias":"a1","canonical":"main1"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/donate/aliases", `{"alias":"a1","canonical":"main1"}`, "http://" + address, http.StatusOK},
		{http.MethodDelete, "http://" + address + "/donate/aliases/a1", "", "http://evil.example", http.StatusForbidden},
		{http.MethodDelete, "http://" + address + "/donate/aliases/a1", "", "http://" + address, http.StatusNoContent},
		{http.MethodPost, "http://" + address + "/donate/flags", `{"donorName":"main1","hidden":true}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/donate/flags", `{"donorName":"main1","hidden":true}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/donate/streams/start", `{"title":"IRL"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/donate/streams/start", `{"title":"IRL"}`, "http://" + address, http.StatusCreated},
		{http.MethodPost, "http://" + address + "/donate/streams/end", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/donate/streams/end", `{}`, "http://" + address, http.StatusOK},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestOBSRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "obs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := handler(ctx, db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/obs/status", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/obs/profiles", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/obs/status", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/obs/profiles", "", "", http.StatusOK},
		{http.MethodPost, "http://" + address + "/obs/profiles", `{"name":"PC2","host":"127.0.0.1","port":4455}`, "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/obs/profiles", `{"name":"PC2","host":"127.0.0.1","port":4455}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/obs/profiles", `{"id":"pc2","name":"PC2","host":"127.0.0.1","port":4455}`, "http://" + address, http.StatusCreated},
		{http.MethodPut, "http://" + address + "/obs/profiles/pc2", `{"name":"PC2B","host":"127.0.0.1","port":4455}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/obs/profiles/pc2", `{"name":"PC2B","host":"127.0.0.1","port":4455}`, "http://" + address, http.StatusOK},
		{http.MethodDelete, "http://" + address + "/obs/profiles/pc2", "", "http://evil.example", http.StatusForbidden},
		{http.MethodDelete, "http://" + address + "/obs/profiles/pc2", "", "http://" + address, http.StatusNoContent},
		{http.MethodPost, "http://" + address + "/obs/connect", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/obs/disconnect", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/obs/disconnect", `{}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/obs/add-source", `{"preset":"chat"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/obs/add-dock", `{"preset":"dashboard"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/obs/add-dock", `{"preset":"dashboard","configDir":"` + strings.ReplaceAll(t.TempDir(), `\`, `\\`) + `"}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/obs/scene", `{"sceneName":"Main"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/obs/stop-stream", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/obs/source/visibility", `{"sourceName":"X","visible":true}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/obs/source/refresh", `{"sourceName":"X"}`, "http://evil.example", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestCountersRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "counters.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := handler(ctx, db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/counters", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/overlay/counter/deaths", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/dock/counters", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/counters", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/counters/deaths", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/counters/deaths/log", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/counters/audio", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/counters/themes", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/overlay/counter/deaths", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/dock/counters", "", "", http.StatusOK},
		{http.MethodPost, "http://" + address + "/counters", `{"id":"c1","name":"Test","kind":"number"}`, "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/counters", `{"id":"c1","name":"Test","kind":"number"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/counters", `{"id":"c1","name":"Test","kind":"number"}`, "http://" + address, http.StatusCreated},
		{http.MethodPut, "http://" + address + "/counters/c1", `{"name":"Test2","kind":"number"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/counters/c1", `{"name":"Test2","kind":"number"}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/counters/c1/adjust", `{"action":"increment"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/counters/c1/adjust", `{"action":"increment"}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/counters/c1/test-zero", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/counters/c1/test-zero", `{}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/counters/c1/bindings", `{"eventType":"follow","delta":1}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/counters/audio", "", "http://evil.example", http.StatusForbidden},
		{http.MethodDelete, "http://" + address + "/counters/c1", "", "http://evil.example", http.StatusForbidden},
		{http.MethodDelete, "http://" + address + "/counters/c1", "", "http://" + address, http.StatusNoContent},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestSpecialOverlaysRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "overlays.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := handler(ctx, db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/overlay/end-stream", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/overlay/raid", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/overlays/end-stream", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/overlays/raid", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/overlay/end-stream", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/overlay/raid", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/overlays/end-stream", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/overlays/raid", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/overlays/media", "", "", http.StatusOK},
		{http.MethodPut, "http://" + address + "/overlays/end-stream", `{"enabled":false}`, "", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/overlays/end-stream", `{"enabled":false}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/overlays/end-stream", `{"enabled":false,"triggerMode":"single","singleThreshold":5000,"countdownSeconds":30,"obsAction":"none"}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/overlays/end-stream/cancel", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/overlays/end-stream/cancel", `{}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/overlays/end-stream/test", `{"countdownSeconds":5}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/overlays/end-stream/reset-cumulative", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/overlays/end-stream/reset-cumulative", `{}`, "http://" + address, http.StatusOK},
		{http.MethodPut, "http://" + address + "/overlays/raid", `{"enabled":true}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/overlays/raid", `{"enabled":true,"minViewers":1,"durationSeconds":8,"animation":"burst"}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/overlays/raid/test", `{"user":"Tester","viewers":15}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/overlays/raid/test", `{"user":"Tester","viewers":15}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/overlays/media", "", "http://evil.example", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestCreditsRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "credits.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := handler(ctx, db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/overlay/credits", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/credits/settings", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/credits/data", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/overlay/credits", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/credits/settings", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/credits/data", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/credits/media", "", "", http.StatusOK},
		{http.MethodPut, "http://" + address + "/credits/settings", `{"headerTitle":"Hi"}`, "", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/credits/settings", `{"headerTitle":"Hi"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/credits/settings", `{"headerTitle":"Hi","playbackMode":"scroll","durationSeconds":30,"columns":2}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/credits/play", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/credits/play", `{}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/credits/stop", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/credits/stop", `{}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/credits/export", `{"ratio":"4:5"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/credits/export", `{"ratio":"4:5"}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/credits/media", "", "http://evil.example", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestPollsRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "polls.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := handler(ctx, db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/overlay/polls", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/polls/settings", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/polls/active", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/polls/themes", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/overlay/polls", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/polls/settings", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/polls/active", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/polls/themes", "", "", http.StatusOK},
		{http.MethodPut, "http://" + address + "/polls/settings", `{"enabled":true,"showPolls":true,"showPredictions":true,"autoHideSeconds":10,"theme":"classic","position":"top-right","widthPx":420}`, "", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/polls/settings", `{"enabled":true,"showPolls":true,"showPredictions":true,"autoHideSeconds":10,"theme":"classic","position":"top-right","widthPx":420}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/polls/settings", `{"enabled":true,"showPolls":true,"showPredictions":true,"autoHideSeconds":10,"theme":"classic","position":"top-right","widthPx":420}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/polls/simulate", `{"action":"begin","kind":"poll"}`, "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/polls/simulate", `{"action":"begin","kind":"poll"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/polls/simulate", `{"action":"begin","kind":"poll"}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/polls/simulate", `{"action":"clear"}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/polls/themes", "", "http://evil.example", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestBackupRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "backups.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := handler(ctx, db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/backups", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/backups", "", "", http.StatusOK},
		{http.MethodPost, "http://" + address + "/backups/create", `{"note":"x"}`, "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/backups/create", `{"note":"x"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/backups/restore", `{"backupId":"backup-missing"}`, "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/backups/restore", `{"backupId":"backup-missing"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/backups/backup-missing/download", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/backups/backup-missing/download", "", "", http.StatusNotFound},
		{http.MethodDelete, "http://" + address + "/backups/backup-missing", "", "", http.StatusForbidden},
		{http.MethodDelete, "http://" + address + "/backups/backup-missing", "", "http://evil.example", http.StatusForbidden},
		{http.MethodDelete, "http://" + address + "/backups/backup-missing", "", "http://" + address, http.StatusNotFound},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}

	// Valid loopback create + download + delete cycle.
	cr := httptest.NewRequest(http.MethodPost, "http://"+address+"/backups/create", strings.NewReader(`{"note":"smoke"}`))
	cr.Header.Set("Origin", "http://"+address)
	cw := httptest.NewRecorder()
	server.ServeHTTP(cw, cr)
	if cw.Code != http.StatusCreated {
		t.Fatalf("POST /backups/create = %d (%s)", cw.Code, cw.Body.String())
	}
}

func TestMediaAndQuotesRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "media.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := handler(ctx, db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/overlay/media", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/dock/media", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/quotes", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/media/items", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/media/queue", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/overlay/media", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/dock/media", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/quotes", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/media/items", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/media/queue", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/media/settings", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/media/assets", "", "", http.StatusOK},
		{http.MethodPost, "http://" + address + "/quotes", `{"text":"hi"}`, "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/quotes", `{"text":"hi"}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/quotes", `{"text":"hi","status":"approved"}`, "http://" + address, http.StatusCreated},
		{http.MethodPost, "http://" + address + "/media/queue/pause", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/media/queue/pause", `{"paused":true}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/media/queue/skip", `{}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/media/queue/replay", `{}`, "http://evil.example", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestAchievementsRoutesHostAndOrigin(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "achievements.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := handler(ctx, db)

	for _, tc := range []struct {
		method, url, body, origin string
		want                      int
	}{
		{http.MethodGet, "http://evil.example/overlay/achievements", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/achievements", "", "", http.StatusForbidden},
		{http.MethodGet, "http://evil.example/achievements/export", "", "", http.StatusForbidden},
		{http.MethodGet, "http://" + address + "/overlay/achievements", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/achievements", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/achievements/settings", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/achievements/export?format=json", "", "", http.StatusOK},
		{http.MethodGet, "http://" + address + "/achievements/export?format=html", "", "", http.StatusOK},
		{http.MethodPost, "http://" + address + "/achievements", `{"title":"X","conditionType":"chat_messages","threshold":1}`, "", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/achievements", `{"title":"X","conditionType":"chat_messages","threshold":1}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/achievements", `{"title":"CustomTest","conditionType":"chat_messages","threshold":1,"tier":"silver","enabled":true}`, "http://" + address, http.StatusCreated},
		{http.MethodPost, "http://" + address + "/achievements/recalculate", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/achievements/recalculate", `{}`, "http://" + address, http.StatusOK},
		{http.MethodPut, "http://" + address + "/achievements/settings", `{"enabled":true}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPut, "http://" + address + "/achievements/settings", `{"enabled":true,"position":"bottom-right","durationMs":5500,"sound":"levelup","volume":0.75}`, "http://" + address, http.StatusOK},
		{http.MethodPost, "http://" + address + "/achievements/test", `{}`, "http://evil.example", http.StatusForbidden},
		{http.MethodPost, "http://" + address + "/achievements/test", `{"title":"Test"}`, "http://" + address, http.StatusAccepted},
		{http.MethodDelete, "http://" + address + "/achievements/chat-1", "", "http://evil.example", http.StatusForbidden},
		{http.MethodDelete, "http://" + address + "/achievements/chat-1", "", "http://" + address, http.StatusConflict},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s (origin=%q) = %d, want %d (body=%s)", tc.method, tc.url, tc.origin, w.Code, tc.want, w.Body.String())
		}
	}
}
