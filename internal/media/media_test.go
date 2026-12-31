package media

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/bot"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/chat"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/donations"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/storage"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/twitch"
)

type fakeAuth struct {
	mu   sync.Mutex
	sess twitch.Session
}

func (f *fakeAuth) Session() twitch.Session {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sess
}

func (f *fakeAuth) AccessToken(context.Context) (string, error) {
	return "fake-token", nil
}

func (f *fakeAuth) RefreshToken(context.Context) (string, error) {
	return "fake-token", nil
}

type fakeBotReg struct {
	cmd bot.BuiltinCommand
}

func (f *fakeBotReg) RegisterBuiltin(cmd bot.BuiltinCommand) error {
	f.cmd = cmd
	return nil
}

func TestSerialQueueConcurrentRedemptionsNoOverlapPauseSkipAndFreeReplay(t *testing.T) {
	dataDir := t.TempDir()
	db, err := storage.Open(filepath.Join(dataDir, "media.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	bus := new(events.Bus)
	ch, unsub := bus.Subscribe()
	defer unsub()

	var helixCalls atomic.Int32
	helix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		helixCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer helix.Close()

	svc := NewService(ctx, db, bus, nil, Options{
		DataDir:      dataDir,
		HelixBaseURL: helix.URL,
		DurationUnit: time.Millisecond,
		GapDuration:  10 * time.Millisecond,
	})
	svc.Start(nil)

	item, err := svc.store.CreateItem(ctx, MediaItem{
		Name:         "Meme",
		ActionKind:   ActionMedia,
		TextTemplate: "{user}: {input}",
		Preset:       PresetComic,
		DurationMs:   60,
		Volume:       0.8,
		RewardID:     "rew-meme",
		RewardTitle:  "Play Meme",
		Enabled:      true,
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	// Pause queue, enqueue 2 concurrent redemptions -> nothing starts yet.
	svc.SetPaused(true)
	var wg sync.WaitGroup
	for _, msg := range []string{"first", "second"} {
		wg.Add(1)
		go func(m string) {
			defer wg.Done()
			svc.HandleRedemption(ctx, donations.RedemptionEvent{
				ID:          "red-" + m,
				RewardID:    item.RewardID,
				RewardTitle: item.RewardTitle,
				UserName:    "Viewer",
				UserInput:   m,
			})
		}(msg)
	}
	wg.Wait()
	if snap := svc.QueueSnapshot(ctx); len(snap.Waiting) != 2 || snap.Current != nil {
		t.Fatalf("expected 2 waiting while paused, got %+v", snap)
	}

	// Resume queue and track strictly serial play events.
	svc.SetPaused(false)
	var (
		played []QueueEntry
		sawSkp bool
	)
	waitEvent := func(wantTopic string) QueueEntry {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case ev := <-ch:
				if ev.Topic == "media.skip" {
					sawSkp = true
				}
				if ev.Topic == wantTopic {
					var e QueueEntry
					_ = json.Unmarshal([]byte(ev.Data), &e)
					return e
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s", wantTopic)
				return QueueEntry{}
			}
		}
	}

	p1 := waitEvent("media.play")
	played = append(played, p1)
	if !svc.SkipCurrent() {
		t.Fatal("expected SkipCurrent to return true")
	}
	p2 := waitEvent("media.play")
	played = append(played, p2)
	if p1.ID == p2.ID {
		t.Fatalf("expected distinct queue entries, got %d twice", p1.ID)
	}
	if !sawSkp {
		// Wait briefly for skip event if reordered.
		deadline := time.After(1 * time.Second)
		for !sawSkp {
			select {
			case ev := <-ch:
				if ev.Topic == "media.skip" {
					sawSkp = true
				}
			case <-deadline:
				t.Fatal("expected media.skip event")
			}
		}
	}

	// Wait until queue drains.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if svc.QueueSnapshot(ctx).Current == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Free replay re-enqueues without calling Twitch Helix.
	replayed, err := svc.ReplayEntry(ctx, played[0].ID)
	if err != nil {
		t.Fatalf("ReplayEntry failed: %v", err)
	}
	if !replayed.FreeReplay {
		t.Fatal("expected FreeReplay == true")
	}
	p3 := waitEvent("media.play")
	if !p3.FreeReplay || p3.Body != played[0].Body {
		t.Fatalf("unexpected replayed item: %+v", p3)
	}
	if helixCalls.Load() != 0 {
		t.Fatalf("free replay must never touch Twitch API; calls=%d", helixCalls.Load())
	}
}

func TestQuoteModerationBlocksUnapprovedAndBotCommandFlow(t *testing.T) {
	dataDir := t.TempDir()
	db, err := storage.Open(filepath.Join(dataDir, "quotes.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	mux := http.NewServeMux()
	botReg := &fakeBotReg{}
	svc := Register(ctx, mux, db, new(events.Bus), nil, botReg, Options{
		DataDir:      dataDir,
		DurationUnit: time.Millisecond,
		GapDuration:  5 * time.Millisecond,
	})
	if botReg.cmd.Trigger != "!quote" {
		t.Fatalf("expected !quote builtin registered, got %+v", botReg.cmd)
	}

	// Submit quote in default manual mode -> pending.
	reply, err := botReg.cmd.Handler(ctx, bot.Invocation{
		RawArgs: "Hold my coffee — Streamer",
		Message: chat.Message{Author: "Viewer1"},
		Role:    bot.RoleEveryone,
	})
	if err != nil || !strings.Contains(reply, "модерацию") {
		t.Fatalf("unexpected !quote submit reply: %q, err=%v", reply, err)
	}

	// Search by author/submitter/text works.
	found, err := svc.store.ListQuotes(ctx, "Viewer1", "")
	if err != nil || len(found) != 1 || found[0].Status != QuotePending || found[0].Author != "Streamer" {
		t.Fatalf("unexpected pending quote: %+v, err=%v", found, err)
	}
	qid := found[0].ID

	// Playing pending quote via HTTP returns 409 Conflict.
	pw := httptest.NewRecorder()
	mux.ServeHTTP(pw, httptest.NewRequest(http.MethodPost, "/quotes/"+strconvFormat(qid)+"/play", nil))
	if pw.Code != http.StatusConflict {
		t.Fatalf("play pending quote status = %d, want 409", pw.Code)
	}

	// Random approved quote returns 404 while none approved.
	rw := httptest.NewRecorder()
	mux.ServeHTTP(rw, httptest.NewRequest(http.MethodPost, "/quotes/random", nil))
	if rw.Code != http.StatusNotFound {
		t.Fatalf("random quote with only pending = %d, want 404", rw.Code)
	}

	// Bot lookup for pending quote blocks playback.
	rep2, _ := botReg.cmd.Handler(ctx, bot.Invocation{RawArgs: strconvFormat(qid), Role: bot.RoleEveryone})
	if strings.Contains(rep2, "Hold my coffee") {
		t.Fatalf("bot leaked unapproved quote: %q", rep2)
	}

	// Approve quote -> playback now succeeds.
	if _, err := svc.store.UpdateQuote(ctx, qid, Quote{Status: QuoteApproved}, time.Now()); err != nil {
		t.Fatal(err)
	}
	aw := httptest.NewRecorder()
	mux.ServeHTTP(aw, httptest.NewRequest(http.MethodPost, "/quotes/"+strconvFormat(qid)+"/play", nil))
	if aw.Code != http.StatusOK {
		t.Fatalf("play approved quote status = %d, want 200 (%s)", aw.Code, aw.Body.String())
	}

	// Switch to auto moderation -> new !quote submissions are immediately approved.
	cfg := DefaultSettings()
	cfg.QuoteModeration = ModAuto
	_ = svc.store.SaveSettings(ctx, cfg)
	svc.mu.Lock()
	svc.settings = cfg
	svc.mu.Unlock()
	rep3, _ := botReg.cmd.Handler(ctx, bot.Invocation{
		RawArgs: "GG WP — Pro",
		Message: chat.Message{Author: "Viewer2"},
		Role:    bot.RoleEveryone,
	})
	if !strings.Contains(rep3, "очередь") {
		t.Fatalf("expected auto-approved reply, got %q", rep3)
	}
}

func strconvFormat(id int64) string {
	b, _ := json.Marshal(id)
	return string(b)
}

func TestTwitchHelixCustomRewardsListCreateAndScopeGate(t *testing.T) {
	helix := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/channel_points/custom_rewards" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "r-1", "title": "Show Meme", "cost": 500, "is_enabled": true},
				},
			})
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"id": "r-2", "title": "Save Quote", "cost": 1000, "is_user_input_required": true, "is_enabled": true},
			},
		})
	}))
	defer helix.Close()

	auth := &fakeAuth{sess: twitch.Session{
		Active:   true,
		ClientID: "cid1234567890",
		UserID:   "999",
		Scopes:   []string{twitch.ScopeReadChat},
	}}
	db, err := storage.Open(filepath.Join(t.TempDir(), "helix.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mux := http.NewServeMux()
	Register(t.Context(), mux, db, nil, auth, nil, Options{
		HelixBaseURL: helix.URL,
	})

	// Missing channel:manage:redemptions -> 403.
	gw := httptest.NewRecorder()
	mux.ServeHTTP(gw, httptest.NewRequest(http.MethodGet, "/media/twitch/rewards", nil))
	if gw.Code != http.StatusForbidden {
		t.Fatalf("missing scope GET rewards = %d, want 403", gw.Code)
	}

	// Grant scope -> list & create work.
	auth.sess.Scopes = append(auth.sess.Scopes, twitch.ScopeManageRedemptions)
	gw2 := httptest.NewRecorder()
	mux.ServeHTTP(gw2, httptest.NewRequest(http.MethodGet, "/media/twitch/rewards", nil))
	if gw2.Code != http.StatusOK || !strings.Contains(gw2.Body.String(), "Show Meme") {
		t.Fatalf("GET rewards = %d (%s)", gw2.Code, gw2.Body.String())
	}

	cw := httptest.NewRecorder()
	mux.ServeHTTP(cw, httptest.NewRequest(http.MethodPost, "/media/twitch/rewards", strings.NewReader(`{"title":"Save Quote","cost":1000,"isUserInputRequired":true}`)))
	if cw.Code != http.StatusCreated || !strings.Contains(cw.Body.String(), "r-2") {
		t.Fatalf("POST rewards = %d (%s)", cw.Code, cw.Body.String())
	}
}

func TestMediaAssetsUploadServeDeleteAndTraversal(t *testing.T) {
	dataDir := t.TempDir()
	db, err := storage.Open(filepath.Join(dataDir, "assets.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mux := http.NewServeMux()
	Register(t.Context(), mux, db, nil, nil, nil, Options{DataDir: dataDir})

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "funny.png")
	_, _ = fw.Write([]byte("fake-png-bytes"))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/media/assets", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	uw := httptest.NewRecorder()
	mux.ServeHTTP(uw, req)
	if uw.Code != http.StatusCreated {
		t.Fatalf("upload asset = %d (%s)", uw.Code, uw.Body.String())
	}
	var saved AssetFile
	if err := json.Unmarshal(uw.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}

	sw := httptest.NewRecorder()
	mux.ServeHTTP(sw, httptest.NewRequest(http.MethodGet, saved.URL, nil))
	if sw.Code != http.StatusOK || sw.Body.String() != "fake-png-bytes" {
		t.Fatalf("serve asset = %d (%q)", sw.Code, sw.Body.String())
	}

	tw := httptest.NewRecorder()
	mux.ServeHTTP(tw, httptest.NewRequest(http.MethodGet, "/media/assets/..%2Fsecret.png", nil))
	if tw.Code != http.StatusNotFound && tw.Code != http.StatusBadRequest {
		t.Fatalf("traversal asset = %d, want 404/400", tw.Code)
	}

	dw := httptest.NewRecorder()
	mux.ServeHTTP(dw, httptest.NewRequest(http.MethodDelete, saved.URL, nil))
	if dw.Code != http.StatusNoContent {
		t.Fatalf("delete asset = %d", dw.Code)
	}
}
