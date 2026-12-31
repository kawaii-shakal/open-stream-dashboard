package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/bot"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/donations"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/twitch"
)

type BotRegistrar interface {
	RegisterBuiltin(cmd bot.BuiltinCommand) error
}

type Options struct {
	DataDir          string
	OverlayHTML      []byte
	DockHTML         []byte
	BroadcasterLogin func() string
	HelixBaseURL     string
	HTTPClient       *http.Client
	Now              func() time.Time
	DurationUnit     time.Duration
	GapDuration      time.Duration
}

type Service struct {
	ctx    context.Context
	store  *Store
	assets *AssetStore
	bus    *events.Bus
	auth   AuthProvider
	opts   Options

	mu         sync.Mutex
	settings   Settings
	paused     bool
	current    *QueueEntry
	lastPlayed *QueueEntry
	skipID     int64

	wakeCh chan struct{}
	skipCh chan struct{}
}

func Register(ctx context.Context, mux *http.ServeMux, db *sql.DB, bus *events.Bus, auth AuthProvider, botReg BotRegistrar, opts Options) *Service {
	svc := NewService(ctx, db, bus, auth, opts)
	svc.Start(botReg)

	mux.HandleFunc("GET /overlay/media", svc.handleOverlayHTML)
	mux.HandleFunc("GET /dock/media", svc.handleDockHTML)

	mux.HandleFunc("GET /quotes", svc.handleListQuotes)
	mux.HandleFunc("POST /quotes", svc.handleCreateQuote)
	mux.HandleFunc("PUT /quotes/{id}", svc.handleUpdateQuote)
	mux.HandleFunc("DELETE /quotes/{id}", svc.handleDeleteQuote)
	mux.HandleFunc("POST /quotes/random", svc.handlePlayRandomQuote)
	mux.HandleFunc("POST /quotes/{id}/play", svc.handlePlayQuote)

	mux.HandleFunc("GET /media/settings", svc.handleGetSettings)
	mux.HandleFunc("PUT /media/settings", svc.handlePutSettings)

	mux.HandleFunc("GET /media/items", svc.handleListItems)
	mux.HandleFunc("POST /media/items", svc.handleCreateItem)
	mux.HandleFunc("PUT /media/items/{id}", svc.handleUpdateItem)
	mux.HandleFunc("DELETE /media/items/{id}", svc.handleDeleteItem)
	mux.HandleFunc("POST /media/items/{id}/play", svc.handlePlayItem)

	mux.HandleFunc("GET /media/queue", svc.handleGetQueue)
	mux.HandleFunc("POST /media/queue/pause", svc.handlePauseQueue)
	mux.HandleFunc("POST /media/queue/skip", svc.handleSkipQueue)
	mux.HandleFunc("POST /media/queue/replay", svc.handleReplayQueue)
	mux.HandleFunc("POST /media/queue/clear", svc.handleClearQueue)

	mux.HandleFunc("GET /media/assets", svc.handleListAssets)
	mux.HandleFunc("POST /media/assets", svc.handleUploadAsset)
	mux.HandleFunc("GET /media/assets/{name}", svc.handleServeAsset)
	mux.HandleFunc("DELETE /media/assets/{name}", svc.handleDeleteAsset)

	mux.HandleFunc("GET /media/twitch/rewards", svc.handleListRewards)
	mux.HandleFunc("POST /media/twitch/rewards", svc.handleCreateReward)
	return svc
}

func NewService(ctx context.Context, db *sql.DB, bus *events.Bus, auth AuthProvider, opts Options) *Service {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.DurationUnit <= 0 {
		opts.DurationUnit = time.Millisecond
	}
	if opts.GapDuration == 0 {
		opts.GapDuration = 250 * time.Millisecond
	}
	store := NewStore(db)
	store.MarkStalePlayingDone(ctx)
	cfg, err := store.GetSettings(ctx)
	if err != nil {
		cfg = DefaultSettings()
	}
	assetDir := ""
	if opts.DataDir != "" {
		assetDir = filepath.Join(opts.DataDir, "media", "library")
	}
	return &Service{
		ctx:      ctx,
		store:    store,
		assets:   NewAssetStore(assetDir),
		bus:      bus,
		auth:     auth,
		opts:     opts,
		settings: cfg,
		wakeCh:   make(chan struct{}, 1),
		skipCh:   make(chan struct{}, 1),
	}
}

func (s *Service) Start(botReg BotRegistrar) {
	if botReg != nil {
		_ = botReg.RegisterBuiltin(bot.BuiltinCommand{
			Trigger:        "!quote",
			Description:    "Показать случайную цитату, цитату по номеру или предложить новую",
			Group:          "quotes",
			Permission:     bot.RoleEveryone,
			CooldownGlobal: 2,
			CooldownUser:   5,
			Handler:        s.handleQuoteCommand,
		})
	}
	if s.bus != nil {
		go s.busLoop()
	}
	go s.playLoop()
}

func (s *Service) wake() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

func (s *Service) publish(topic string, payload any) {
	if s.bus == nil {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	s.bus.Publish(events.Event{Topic: topic, Data: string(data)})
}

func (s *Service) publishQueue() {
	s.publish("media.queue", s.QueueSnapshot(s.ctx))
}

func (s *Service) currentSettings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings
}

func (s *Service) QueueSnapshot(ctx context.Context) QueueStatus {
	waiting, _ := s.store.ListQueueByStatus(ctx, QueueQueued, 50)
	recent, _ := s.store.ListRecentPlayed(ctx, 20)
	pending := s.store.CountPendingQuotes(ctx)

	var (
		connected bool
		manageOK  bool
	)
	if s.auth != nil {
		sess := s.auth.Session()
		connected = sess.Active
		manageOK = sess.Active && sess.HasScope(twitch.ScopeManageRedemptions)
	}

	s.mu.Lock()
	paused := s.paused
	var cur *QueueEntry
	if s.current != nil {
		cp := *s.current
		cur = &cp
	}
	hasReplay := s.lastPlayed != nil || len(recent) > 0
	s.mu.Unlock()

	if waiting == nil {
		waiting = []QueueEntry{}
	}
	if recent == nil {
		recent = []QueueEntry{}
	}
	return QueueStatus{
		Paused:             paused,
		Current:            cur,
		Waiting:            waiting,
		Recent:             recent,
		HasReplay:          hasReplay,
		PendingQuotes:      pending,
		ScopeManageGranted: manageOK,
		TwitchConnected:    connected,
	}
}

func (s *Service) enqueueEntry(ctx context.Context, e QueueEntry) (QueueEntry, error) {
	waiting, _ := s.store.ListQueueByStatus(ctx, QueueQueued, MaxQueueSize+1)
	if len(waiting) >= MaxQueueSize {
		return QueueEntry{}, ErrQueueFull
	}
	e.Status = QueueQueued
	e.Preset = NormalizePreset(e.Preset)
	if e.DurationMs <= 0 {
		e.DurationMs = DefaultDurationMs
	}
	if e.CreatedAt == "" {
		e.CreatedAt = s.opts.Now().UTC().Format(time.RFC3339)
	}
	saved, err := s.store.InsertQueueEntry(ctx, e)
	if err != nil {
		return QueueEntry{}, err
	}
	s.wake()
	s.publishQueue()
	return saved, nil
}

func (s *Service) enqueueQuote(ctx context.Context, q Quote, freeReplay bool) (QueueEntry, error) {
	if q.Status != QuoteApproved {
		return QueueEntry{}, ErrQuoteNotApproved
	}
	cfg := s.currentSettings()
	title := fmt.Sprintf("Цитата #%d", q.ID)
	if q.Game != "" {
		title += " · " + q.Game
	}
	return s.enqueueEntry(ctx, QueueEntry{
		ItemType:   EntryQuote,
		RefID:      strconv.FormatInt(q.ID, 10),
		Title:      title,
		Body:       q.Text,
		Author:     q.Author,
		Submitter:  q.Submitter,
		Preset:     cfg.DefaultPreset,
		DurationMs: cfg.DefaultQuoteDurationMs,
		Volume:     cfg.DefaultVolume,
		FreeReplay: freeReplay,
	})
}

func (s *Service) enqueueMediaItem(ctx context.Context, item MediaItem, user, input string, freeReplay bool) (QueueEntry, error) {
	body := ExpandTemplate(item.TextTemplate, user, input, item.Name)
	if body == "" && strings.TrimSpace(input) != "" {
		body = clampRunes(input, maxQuoteTextRunes)
	}
	return s.enqueueEntry(ctx, QueueEntry{
		ItemType:   EntryMedia,
		RefID:      item.ID,
		Title:      item.Name,
		Body:       body,
		Author:     user,
		Submitter:  user,
		MediaURL:   item.MediaURL,
		MediaKind:  item.MediaKind,
		SoundURL:   item.SoundURL,
		Preset:     item.Preset,
		DurationMs: item.DurationMs,
		Volume:     item.Volume,
		FreeReplay: freeReplay,
	})
}

func (s *Service) playLoop() {
	for {
		if s.ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		paused := s.paused
		s.mu.Unlock()
		if paused {
			select {
			case <-s.ctx.Done():
				return
			case <-s.wakeCh:
				continue
			}
		}

		waiting, err := s.store.ListQueueByStatus(s.ctx, QueueQueued, 1)
		if err != nil || len(waiting) == 0 {
			select {
			case <-s.ctx.Done():
				return
			case <-s.wakeCh:
				continue
			}
		}

		entry := waiting[0]
		playedAt := s.opts.Now().UTC().Format(time.RFC3339)
		entry.Status = QueuePlaying
		entry.PlayedAt = playedAt
		s.store.UpdateQueueStatus(s.ctx, entry.ID, QueuePlaying, playedAt)

		if !entry.FreeReplay {
			if entry.ItemType == EntryQuote {
				if qid, perr := strconv.ParseInt(entry.RefID, 10, 64); perr == nil {
					s.store.IncrementQuotePlay(s.ctx, qid)
				}
			} else if entry.ItemType == EntryMedia && entry.RefID != "" {
				s.store.IncrementItemPlay(s.ctx, entry.RefID)
			}
		}

		// Drain any stale skip signal before starting playback.
		select {
		case <-s.skipCh:
		default:
		}
		s.mu.Lock()
		cp := entry
		s.current = &cp
		cpLast := entry
		s.lastPlayed = &cpLast
		s.skipID = 0
		s.mu.Unlock()

		s.publish("media.play", entry)
		s.publishQueue()

		dur := time.Duration(entry.DurationMs) * s.opts.DurationUnit
		if dur <= 0 {
			dur = time.Duration(DefaultDurationMs) * s.opts.DurationUnit
		}
		timer := time.NewTimer(dur)
		skipped := false
		select {
		case <-s.ctx.Done():
			timer.Stop()
			s.store.UpdateQueueStatus(context.Background(), entry.ID, QueueCompleted, playedAt)
			s.mu.Lock()
			s.current = nil
			s.mu.Unlock()
			return
		case <-s.skipCh:
			timer.Stop()
			skipped = true
		case <-timer.C:
		}

		finalStatus := QueueCompleted
		if skipped {
			finalStatus = QueueSkipped
			s.publish("media.skip", map[string]any{"id": entry.ID})
		}
		s.store.UpdateQueueStatus(s.ctx, entry.ID, finalStatus, playedAt)
		s.store.TrimQueueHistory(s.ctx, 100)

		s.mu.Lock()
		s.current = nil
		s.mu.Unlock()
		s.publishQueue()

		if s.opts.GapDuration > 0 {
			gap := time.NewTimer(s.opts.GapDuration)
			select {
			case <-s.ctx.Done():
				gap.Stop()
				return
			case <-gap.C:
			}
		}
	}
}

func (s *Service) SetPaused(paused bool) QueueStatus {
	s.mu.Lock()
	s.paused = paused
	s.mu.Unlock()
	if !paused {
		s.wake()
	}
	s.publishQueue()
	return s.QueueSnapshot(s.ctx)
}

func (s *Service) SkipCurrent() bool {
	s.mu.Lock()
	if s.current == nil {
		s.mu.Unlock()
		return false
	}
	s.skipID = s.current.ID
	s.mu.Unlock()
	select {
	case s.skipCh <- struct{}{}:
	default:
	}
	return true
}

func (s *Service) ReplayEntry(ctx context.Context, entryID int64) (QueueEntry, error) {
	var src QueueEntry
	if entryID > 0 {
		found, err := s.store.GetQueueEntry(ctx, entryID)
		if err != nil {
			return QueueEntry{}, err
		}
		src = found
	} else {
		s.mu.Lock()
		if s.lastPlayed != nil {
			src = *s.lastPlayed
		}
		s.mu.Unlock()
		if src.ID == 0 {
			recent, _ := s.store.ListRecentPlayed(ctx, 1)
			if len(recent) == 0 {
				return QueueEntry{}, ErrNothingReplay
			}
			src = recent[0]
		}
	}
	return s.enqueueEntry(ctx, QueueEntry{
		ItemType:   src.ItemType,
		RefID:      src.RefID,
		Title:      src.Title,
		Body:       src.Body,
		Author:     src.Author,
		Submitter:  src.Submitter,
		MediaURL:   src.MediaURL,
		MediaKind:  src.MediaKind,
		SoundURL:   src.SoundURL,
		Preset:     src.Preset,
		DurationMs: src.DurationMs,
		Volume:     src.Volume,
		FreeReplay: true,
	})
}

func (s *Service) busLoop() {
	ch, unsub := s.bus.Subscribe()
	defer unsub()
	for {
		select {
		case <-s.ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.Topic != "channel.redemption" {
				continue
			}
			var rev donations.RedemptionEvent
			if err := json.Unmarshal([]byte(ev.Data), &rev); err != nil {
				continue
			}
			s.HandleRedemption(s.ctx, rev)
		}
	}
}

func matchesReward(rewardID, rewardTitle string, rev donations.RedemptionEvent) bool {
	if rewardID != "" && rev.RewardID != "" && rewardID == rev.RewardID {
		return true
	}
	if rewardTitle != "" && rev.RewardTitle != "" && strings.EqualFold(rewardTitle, strings.TrimSpace(rev.RewardTitle)) {
		return true
	}
	return false
}

func (s *Service) HandleRedemption(ctx context.Context, rev donations.RedemptionEvent) {
	cfg := s.currentSettings()
	if !cfg.Enabled {
		return
	}
	user := strings.TrimSpace(rev.UserName)
	if user == "" {
		user = strings.TrimSpace(rev.UserLogin)
	}

	items, err := s.store.ListItems(ctx)
	if err == nil {
		for _, it := range items {
			if !it.Enabled || !matchesReward(it.RewardID, it.RewardTitle, rev) {
				continue
			}
			switch it.ActionKind {
			case ActionSaveQuote:
				s.saveQuoteFromTrigger(ctx, rev.UserInput, "", user, cfg)
			case ActionRandomQuote:
				if q, qerr := s.store.RandomApprovedQuote(ctx); qerr == nil {
					_, _ = s.enqueueQuote(ctx, q, false)
				}
			default:
				_, _ = s.enqueueMediaItem(ctx, it, user, rev.UserInput, false)
			}
			return
		}
	}

	if matchesReward(cfg.SaveQuoteRewardID, cfg.SaveQuoteRewardTitle, rev) {
		s.saveQuoteFromTrigger(ctx, rev.UserInput, "", user, cfg)
		return
	}
	if matchesReward(cfg.RandomQuoteRewardID, cfg.RandomQuoteRewardTitle, rev) {
		if q, qerr := s.store.RandomApprovedQuote(ctx); qerr == nil {
			_, _ = s.enqueueQuote(ctx, q, false)
		}
	}
}

func (s *Service) saveQuoteFromTrigger(ctx context.Context, rawText, author, submitter string, cfg Settings) (Quote, error) {
	text := strings.TrimSpace(rawText)
	if text == "" {
		return Quote{}, ErrInvalidInput
	}
	if author == "" {
		for _, sep := range []string{" — ", " – ", " - "} {
			if idx := strings.LastIndex(text, sep); idx > 0 {
				cand := strings.TrimSpace(text[idx+len(sep):])
				left := strings.TrimSpace(text[:idx])
				if left != "" && cand != "" && len([]rune(cand)) <= maxAuthorRunes {
					text = left
					author = cand
					break
				}
			}
		}
	}
	status := QuotePending
	if cfg.QuoteModeration == ModAuto {
		status = QuoteApproved
	}
	q, err := s.store.CreateQuote(ctx, Quote{
		Text:      text,
		Author:    author,
		Submitter: submitter,
		Status:    status,
	}, s.opts.Now())
	if err != nil {
		return Quote{}, err
	}
	s.publish("media.quotes", map[string]any{"action": "created", "id": q.ID, "status": q.Status})
	s.publishQueue()
	if q.Status == QuoteApproved {
		_, _ = s.enqueueQuote(ctx, q, false)
	}
	return q, nil
}

func (s *Service) handleQuoteCommand(ctx context.Context, inv bot.Invocation) (string, error) {
	cfg := s.currentSettings()
	if !cfg.Enabled || !cfg.QuoteCommandEnabled {
		return "", nil
	}
	raw := strings.TrimSpace(inv.RawArgs)
	if raw == "" {
		q, err := s.store.RandomApprovedQuote(ctx)
		if err != nil {
			return "Одобренных цитат пока нет.", nil
		}
		_, _ = s.enqueueQuote(ctx, q, false)
		if q.Author != "" {
			return fmt.Sprintf("Цитата #%d: «%s» — %s", q.ID, q.Text, q.Author), nil
		}
		return fmt.Sprintf("Цитата #%d: «%s»", q.ID, q.Text), nil
	}

	if id, err := strconv.ParseInt(strings.TrimPrefix(raw, "#"), 10, 64); err == nil && id > 0 {
		q, qerr := s.store.GetQuote(ctx, id)
		if qerr != nil || q.Status != QuoteApproved {
			return fmt.Sprintf("Цитата #%d не найдена или ещё не одобрена.", id), nil
		}
		_, _ = s.enqueueQuote(ctx, q, false)
		if q.Author != "" {
			return fmt.Sprintf("Цитата #%d: «%s» — %s", q.ID, q.Text, q.Author), nil
		}
		return fmt.Sprintf("Цитата #%d: «%s»", q.ID, q.Text), nil
	}

	if !bot.RoleAllows(inv.Role, bot.Role(cfg.QuoteCommandRole)) {
		return "", nil
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "add ") {
		raw = strings.TrimSpace(raw[4:])
	} else if strings.HasPrefix(lower, "добавить ") {
		raw = strings.TrimSpace(raw[len("добавить "):])
	}
	submitter := strings.TrimSpace(inv.Message.Author)
	if submitter == "" {
		submitter = strings.TrimSpace(inv.Message.Login)
	}
	q, err := s.saveQuoteFromTrigger(ctx, raw, "", submitter, cfg)
	if err != nil {
		return "Не удалось сохранить цитату.", nil
	}
	if q.Status == QuoteApproved {
		return fmt.Sprintf("Цитата #%d добавлена и поставлена в очередь!", q.ID), nil
	}
	return fmt.Sprintf("Цитата #%d отправлена на модерацию.", q.ID), nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("trailing json")
	}
	return nil
}

func writeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, ErrQuoteNotApproved), errors.Is(err, ErrNothingReplay):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, ErrQueueFull):
		http.Error(w, err.Error(), http.StatusTooManyRequests)
	case errors.Is(err, ErrScopeMissing):
		http.Error(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, ErrAssetTooLarge):
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
	case errors.Is(err, ErrInvalidInput), errors.Is(err, ErrInvalidAsset):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

func (s *Service) handleOverlayHTML(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(s.opts.OverlayHTML)
}

func (s *Service) handleDockHTML(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(s.opts.DockHTML)
}

func (s *Service) handleListQuotes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	status := r.URL.Query().Get("status")
	list, err := s.store.ListQuotes(r.Context(), q, status)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"quotes": list})
}

func (s *Service) handleCreateQuote(w http.ResponseWriter, r *http.Request) {
	var in Quote
	if err := decodeJSON(w, r, &in); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if in.Status == "" {
		cfg := s.currentSettings()
		if cfg.QuoteModeration == ModAuto {
			in.Status = QuoteApproved
		} else {
			in.Status = QuotePending
		}
	}
	created, err := s.store.CreateQuote(r.Context(), in, s.opts.Now())
	if err != nil {
		writeError(w, err)
		return
	}
	s.publish("media.quotes", map[string]any{"action": "created", "id": created.ID})
	s.publishQueue()
	writeJSON(w, http.StatusCreated, created)
}

func (s *Service) handleUpdateQuote(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid quote id", http.StatusBadRequest)
		return
	}
	var in Quote
	if err := decodeJSON(w, r, &in); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	updated, err := s.store.UpdateQuote(r.Context(), id, in, s.opts.Now())
	if err != nil {
		writeError(w, err)
		return
	}
	s.publish("media.quotes", map[string]any{"action": "updated", "id": updated.ID})
	s.publishQueue()
	writeJSON(w, http.StatusOK, updated)
}

func (s *Service) handleDeleteQuote(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid quote id", http.StatusBadRequest)
		return
	}
	if err := s.store.DeleteQuote(r.Context(), id); err != nil {
		writeError(w, err)
		return
	}
	s.publish("media.quotes", map[string]any{"action": "deleted", "id": id})
	s.publishQueue()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handlePlayRandomQuote(w http.ResponseWriter, r *http.Request) {
	q, err := s.store.RandomApprovedQuote(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	entry, err := s.enqueueQuote(r.Context(), q, false)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Service) handlePlayQuote(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid quote id", http.StatusBadRequest)
		return
	}
	q, err := s.store.GetQuote(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	entry, err := s.enqueueQuote(r.Context(), q, false)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Service) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.currentSettings())
}

func (s *Service) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var in Settings
	if err := decodeJSON(w, r, &in); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	norm := NormalizeSettings(in)
	if err := s.store.SaveSettings(r.Context(), norm); err != nil {
		writeError(w, err)
		return
	}
	s.mu.Lock()
	s.settings = norm
	s.mu.Unlock()
	s.publish("media.settings", norm)
	writeJSON(w, http.StatusOK, norm)
}

func (s *Service) handleListItems(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListItems(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Service) handleCreateItem(w http.ResponseWriter, r *http.Request) {
	var in MediaItem
	if err := decodeJSON(w, r, &in); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	created, err := s.store.CreateItem(r.Context(), in, s.opts.Now())
	if err != nil {
		writeError(w, err)
		return
	}
	s.publish("media.items", map[string]any{"action": "created", "id": created.ID})
	writeJSON(w, http.StatusCreated, created)
}

func (s *Service) handleUpdateItem(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in MediaItem
	if err := decodeJSON(w, r, &in); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	updated, err := s.store.UpdateItem(r.Context(), id, in, s.opts.Now())
	if err != nil {
		writeError(w, err)
		return
	}
	s.publish("media.items", map[string]any{"action": "updated", "id": updated.ID})
	writeJSON(w, http.StatusOK, updated)
}

func (s *Service) handleDeleteItem(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteItem(r.Context(), id); err != nil {
		writeError(w, err)
		return
	}
	s.publish("media.items", map[string]any{"action": "deleted", "id": id})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handlePlayItem(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	item, err := s.store.GetItem(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	user := "Тест"
	if s.opts.BroadcasterLogin != nil {
		if b := strings.TrimSpace(s.opts.BroadcasterLogin()); b != "" {
			user = b
		}
	}
	entry, err := s.enqueueMediaItem(r.Context(), item, user, "", false)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Service) handleGetQueue(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.QueueSnapshot(r.Context()))
}

func (s *Service) handlePauseQueue(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paused *bool `json:"paused"`
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
	_ = r.Body.Close()
	if len(strings.TrimSpace(string(raw))) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	if body.Paused != nil {
		writeJSON(w, http.StatusOK, s.SetPaused(*body.Paused))
		return
	}
	s.mu.Lock()
	next := !s.paused
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, s.SetPaused(next))
}

func (s *Service) handleSkipQueue(w http.ResponseWriter, _ *http.Request) {
	skipped := s.SkipCurrent()
	writeJSON(w, http.StatusOK, map[string]any{"skipped": skipped})
}

func (s *Service) handleReplayQueue(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EntryID int64 `json:"entryId"`
	}
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
	_ = r.Body.Close()
	if len(strings.TrimSpace(string(raw))) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	entry, err := s.ReplayEntry(r.Context(), body.EntryID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Service) handleClearQueue(w http.ResponseWriter, r *http.Request) {
	if err := s.store.ClearQueued(r.Context()); err != nil {
		writeError(w, err)
		return
	}
	s.publishQueue()
	writeJSON(w, http.StatusOK, s.QueueSnapshot(r.Context()))
}

func (s *Service) handleListAssets(w http.ResponseWriter, _ *http.Request) {
	list, err := s.assets.List()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"assets": list})
}

func (s *Service) handleUploadAsset(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxAssetBytes+1<<20)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		http.Error(w, "invalid multipart upload", http.StatusBadRequest)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "missing file", http.StatusBadRequest)
		return
	}
	defer file.Close()
	saved, err := s.assets.Save(header.Filename, file)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (s *Service) handleServeAsset(w http.ResponseWriter, r *http.Request) {
	f, root, info, err := s.assets.Open(r.PathValue("name"))
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer root.Close()
	defer f.Close()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func (s *Service) handleDeleteAsset(w http.ResponseWriter, r *http.Request) {
	if err := s.assets.Delete(r.PathValue("name")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handleListRewards(w http.ResponseWriter, r *http.Request) {
	rewards, err := s.ListCustomRewards(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rewards": rewards})
}

func (s *Service) handleCreateReward(w http.ResponseWriter, r *http.Request) {
	var req CreateRewardRequest
	if err := decodeJSON(w, r, &req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	created, err := s.CreateCustomReward(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}
