package achievements

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/bot"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/chat"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/credits"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/donations"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/storage"
)

type fakeBots struct {
	set map[string]bool
}

func (f fakeBots) IsBot(login string) bool {
	return f.set[strings.ToLower(strings.TrimSpace(login))]
}

type fakeChat struct {
	mu   sync.Mutex
	msgs []string
}

func (f *fakeChat) SendMessage(text string) bool {
	f.mu.Lock()
	f.msgs = append(f.msgs, text)
	f.mu.Unlock()
	return true
}

func (f *fakeChat) Messages() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.msgs...)
}

func TestBuiltInCatalogCountAndSeedIdempotency(t *testing.T) {
	cat := BuiltInCatalog()
	if len(cat) != 57 {
		t.Fatalf("BuiltInCatalog len = %d, want 57", len(cat))
	}
	seen := make(map[string]bool, len(cat))
	for _, a := range cat {
		if seen[a.ID] {
			t.Fatalf("duplicate built-in ID %q", a.ID)
		}
		seen[a.ID] = true
		if _, err := NormalizeAchievement(a); err != nil {
			t.Fatalf("invalid built-in %q: %v", a.ID, err)
		}
	}

	db, err := storage.Open(filepath.Join(t.TempDir(), "seed.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	store := NewStore(db)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	if err := store.SeedBuiltIns(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if err := store.SeedBuiltIns(t.Context(), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	list, err := store.ListAchievements(t.Context(), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 57 {
		t.Fatalf("seeded achievements = %d, want 57", len(list))
	}
}

func TestRuleEvaluatorRecalculateIdempotentAndExcludesBots(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "recalc.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := t.Context()
	// Insert 2 real viewers + 1 bot in chat, donations, and channel_events.
	stmts := []struct {
		q    string
		args []any
	}{
		{
			`INSERT INTO chat_messages (id, source, author, login, text, emotes_json, timestamp, kind, deleted) VALUES (?, 'twitch', ?, ?, ?, ?, ?, 'chat', 0)`,
			[]any{"m1", "Alice", "alice", "привет gg!", `[{"id":"1","name":"Kappa"}]`, "2026-12-30T10:00:00Z"},
		},
		{
			`INSERT INTO chat_messages (id, source, author, login, text, emotes_json, timestamp, kind, deleted) VALUES (?, 'twitch', ?, ?, ?, ?, ?, 'chat', 0)`,
			[]any{"m2", "Bob", "bob", "обычное сообщение", `[]`, "2026-12-31T11:00:00Z"},
		},
		{
			`INSERT INTO chat_messages (id, source, author, login, text, emotes_json, timestamp, kind, deleted) VALUES (?, 'twitch', ?, ?, ?, ?, ?, 'chat', 0)`,
			[]any{"m3", "Nightbot", "nightbot", "привет gg спасибо", `[]`, "2026-12-31T09:00:00Z"},
		},
		{
			`INSERT INTO donations (id, provider, external_id, donor_name, amount, currency, amount_base, is_test, excluded, created_at) VALUES ('d1', 'manual', 'e1', 'alice', 600, 'RUB', 600, 0, 0, '2026-12-31T12:00:00Z')`,
			nil,
		},
		{
			`INSERT INTO channel_events (id, provider, external_id, event_type, user_login, user_name, amount, viewers, is_test, created_at) VALUES ('ce1', 'twitch', 'e2', 'raid', 'alice', 'Alice', '', 15, 0, '2026-12-31T12:10:00Z')`,
			nil,
		},
	}
	for _, st := range stmts {
		if _, err := db.ExecContext(ctx, st.q, st.args...); err != nil {
			t.Fatalf("exec %s: %v", st.q, err)
		}
	}

	bots := fakeBots{set: map[string]bool{"nightbot": true}}
	bus := new(events.Bus)
	svc := NewService(ctx, db, bus, Options{
		Bots: bots,
		Now:  func() time.Time { return time.Date(2026, 12, 31, 13, 0, 0, 0, time.UTC) },
	})

	// Seed a stale bot unlock to verify Recalculate purges it.
	if _, err := svc.store.GrantUnlock(ctx, "chat-1", "nightbot", "Nightbot", 1, time.Now()); err != nil {
		t.Fatal(err)
	}

	first, err := svc.Recalculate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first.PurgedBots != 1 {
		t.Fatalf("PurgedBots = %d, want 1", first.PurgedBots)
	}
	if first.ActiveViewers != 2 {
		t.Fatalf("ActiveViewers = %d, want 2 (excluding bot)", first.ActiveViewers)
	}
	if first.NewUnlocks == 0 {
		t.Fatalf("expected new unlocks on first recalculate")
	}

	second, err := svc.Recalculate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second.NewUnlocks != 0 {
		t.Fatalf("second recalculate NewUnlocks = %d, want 0 (idempotent)", second.NewUnlocks)
	}

	botUnlocks, err := svc.store.ListViewerUnlocks(ctx, "nightbot", bots, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(botUnlocks) != 0 {
		t.Fatalf("bot unlocks = %d, want 0", len(botUnlocks))
	}

	achs, err := svc.store.ListAchievements(ctx, bots, 2)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]Achievement, len(achs))
	for _, a := range achs {
		byID[a.ID] = a
	}
	// Both alice and bob unlocked chat-1 => 2/2 = 100.0%.
	if got := byID["chat-1"].RarityPercent; got != 100 {
		t.Fatalf("chat-1 rarity = %v, want 100", got)
	}
	// Only alice unlocked don-cnt-1 => 1/2 = 50.0% (bot must not skew denominator).
	if got := byID["don-cnt-1"].RarityPercent; got != 50 {
		t.Fatalf("don-cnt-1 rarity = %v, want 50", got)
	}
	if byID["raid-v-10"].UnlockedCount != 1 {
		t.Fatalf("raid-v-10 unlocked = %d, want 1", byID["raid-v-10"].UnlockedCount)
	}
	if byID["emote-1"].UnlockedCount != 1 {
		t.Fatalf("emote-1 unlocked = %d, want 1", byID["emote-1"].UnlockedCount)
	}
}

func TestLiveEventToastQueueChatAnnounceBotCommandAndCreditsHook(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	bus := new(events.Bus)
	ch, unsub := bus.Subscribe()
	defer unsub()

	bots := fakeBots{set: map[string]bool{"streamelements": true}}
	sender := &fakeChat{}
	botSvc := bot.Register(ctx, http.NewServeMux(), db, bus, nil, bot.Options{})
	var bonusMu sync.Mutex
	var gotBonus string

	svc := NewService(ctx, db, bus, Options{
		Bots:         bots,
		Chat:         sender,
		DurationUnit: time.Microsecond,
		GapDuration:  time.Millisecond,
		Now:          func() time.Time { return time.Date(2026, 12, 31, 14, 0, 0, 0, time.UTC) },
	})
	svc.OnBonusReward(func(login, displayName, bonusReward string) {
		bonusMu.Lock()
		gotBonus = login + ":" + bonusReward
		bonusMu.Unlock()
	})
	cfg := DefaultSettings()
	cfg.AnnounceChat = true
	if _, err := svc.UpdateSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.CreateAchievement(ctx, Achievement{
		Title:         "Гача-бонус",
		Description:   "Тестовый бонус за первую карту",
		Icon:          "🃏",
		ConditionType: CondGachaPulls,
		Threshold:     1,
		Tier:          TierGold,
		BonusReward:   "1 free pack",
		Enabled:       true,
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	svc.Start(botSvc)

	// Publish a live chat message and a live donation.
	_ = chat.Publish(bus, chat.Message{
		ID:        "live-1",
		Source:    "twitch",
		Author:    "Misha",
		Login:     "misha",
		Text:      "gg привет",
		Timestamp: "2026-12-31T14:00:00Z",
		Kind:      "chat",
	})
	dBytes, _ := json.Marshal(donations.Donation{
		ID:         "d-live-1",
		DonorName:  "misha",
		Amount:     250,
		AmountBase: 250,
	})
	bus.Publish(events.Event{Topic: "donation", Data: string(dBytes)})

	// Trigger gacha hook for bonus reward test.
	svc.RecordGachaPull(ctx, "misha", "Misha")

	// Wait for toast events on SSE bus.
	deadline := time.After(2 * time.Second)
	toasts := 0
	for toasts < 2 {
		select {
		case ev := <-ch:
			if ev.Topic == "achievements.unlock" {
				toasts++
			}
		case <-deadline:
			t.Fatalf("timed out waiting for achievement toasts (got %d)", toasts)
		}
	}

	if msgs := sender.Messages(); len(msgs) == 0 {
		t.Fatalf("expected chat announcement when announceChat=true")
	}
	bonusMu.Lock()
	bVal := gotBonus
	bonusMu.Unlock()
	if bVal != "misha:1 free pack" {
		t.Fatalf("bonus hook = %q, want %q", bVal, "misha:1 free pack")
	}

	// Verify bot command !achievements returns unlocked list.
	reply, err := svc.handleBotCommand(ctx, bot.Invocation{
		Trigger: "!achievements",
		Message: chat.Message{Login: "misha", Author: "Misha"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply, "@Misha") || !strings.Contains(reply, "открыто") {
		t.Fatalf("unexpected !achievements reply: %q", reply)
	}

	// Verify Phase 3.4 Credits integration hook.
	items := svc.CreditsSection(ctx, credits.SecAchievements, time.Time{}, 10)
	if len(items) != 1 || items[0].Name != "Misha" {
		t.Fatalf("CreditsSection = %+v, want single Misha entry", items)
	}
	if other := svc.CreditsSection(ctx, credits.SecDonors, time.Time{}, 10); other != nil {
		t.Fatalf("CreditsSection(donors) should be nil, got %+v", other)
	}
}

func TestAchievementsHTTPCRUDSettingsTestAndExports(t *testing.T) {
	db, err := storage.Open(filepath.Join(t.TempDir(), "http.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	mux := http.NewServeMux()
	bus := new(events.Bus)
	svc := Register(ctx, mux, db, bus, nil, Options{
		OverlayHTML:  []byte("<html>achievements overlay</html>"),
		DurationUnit: time.Microsecond,
		GapDuration:  time.Millisecond,
	})

	// Create custom achievement containing HTML tags to verify HTML export escaping.
	createBody := `{"title":"<script>alert(1)</script>","description":"<b>Win</b>","icon":"🔥","conditionType":"chat_keyword","threshold":1,"keyword":"победа","tier":"gold","enabled":true}`
	cw := httptest.NewRecorder()
	mux.ServeHTTP(cw, httptest.NewRequest(http.MethodPost, "/achievements", strings.NewReader(createBody)))
	if cw.Code != http.StatusCreated {
		t.Fatalf("POST /achievements = %d (%s)", cw.Code, cw.Body.String())
	}
	var created Achievement
	if err := json.Unmarshal(cw.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	// Built-in delete must return 409 Conflict.
	dwBuiltIn := httptest.NewRecorder()
	mux.ServeHTTP(dwBuiltIn, httptest.NewRequest(http.MethodDelete, "/achievements/chat-1", nil))
	if dwBuiltIn.Code != http.StatusConflict {
		t.Fatalf("DELETE built-in = %d, want 409", dwBuiltIn.Code)
	}

	// Update custom achievement.
	uw := httptest.NewRecorder()
	mux.ServeHTTP(uw, httptest.NewRequest(http.MethodPut, "/achievements/"+created.ID, strings.NewReader(`{"title":"<script>alert(2)</script>","description":"Updated","icon":"🔥","conditionType":"chat_keyword","threshold":1,"keyword":"победа","tier":"silver","enabled":true}`)))
	if uw.Code != http.StatusOK {
		t.Fatalf("PUT /achievements/%s = %d (%s)", created.ID, uw.Code, uw.Body.String())
	}

	// Settings PUT & GET.
	sw := httptest.NewRecorder()
	mux.ServeHTTP(sw, httptest.NewRequest(http.MethodPut, "/achievements/settings", strings.NewReader(`{"enabled":true,"position":"top-left","durationMs":4000,"sound":"gong","volume":0.5,"fontFamily":"mono","accentColor":"#112233","textColor":"#ffffff","bgColor":"#000000","announceChat":true,"announceTemplate":"GG {user}: {title}"}`)))
	if sw.Code != http.StatusOK {
		t.Fatalf("PUT /achievements/settings = %d (%s)", sw.Code, sw.Body.String())
	}
	if svc.Settings().Position != PosTopLeft || svc.Settings().Sound != SoundGong {
		t.Fatalf("unexpected saved settings: %+v", svc.Settings())
	}

	// Test toast POST.
	tw := httptest.NewRecorder()
	mux.ServeHTTP(tw, httptest.NewRequest(http.MethodPost, "/achievements/test", strings.NewReader(`{"title":"Тест","tier":"gold"}`)))
	if tw.Code != http.StatusAccepted {
		t.Fatalf("POST /achievements/test = %d (%s)", tw.Code, tw.Body.String())
	}

	// JSON export.
	jw := httptest.NewRecorder()
	mux.ServeHTTP(jw, httptest.NewRequest(http.MethodGet, "/achievements/export?format=json", nil))
	if jw.Code != http.StatusOK || !strings.Contains(jw.Body.String(), "alert(2)") {
		t.Fatalf("GET JSON export = %d, unexpected body", jw.Code)
	}

	// HTML export must escape untrusted script tags.
	hw := httptest.NewRecorder()
	mux.ServeHTTP(hw, httptest.NewRequest(http.MethodGet, "/achievements/export?format=html", nil))
	if hw.Code != http.StatusOK {
		t.Fatalf("GET HTML export = %d", hw.Code)
	}
	if strings.Contains(hw.Body.String(), "<script>alert(2)</script>") {
		t.Fatalf("HTML export failed to escape script tag")
	}
	if !strings.Contains(hw.Body.String(), "&lt;script&gt;alert(2)&lt;/script&gt;") {
		t.Fatalf("HTML export missing escaped title")
	}

	// Delete custom achievement succeeds.
	dw := httptest.NewRecorder()
	mux.ServeHTTP(dw, httptest.NewRequest(http.MethodDelete, "/achievements/"+created.ID, nil))
	if dw.Code != http.StatusNoContent {
		t.Fatalf("DELETE custom = %d, want 204", dw.Code)
	}
}
