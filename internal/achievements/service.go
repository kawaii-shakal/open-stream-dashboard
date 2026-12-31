package achievements

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/bot"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/chat"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/donations"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
)

const (
	maxBodyBytes     = 32768
	maxToastQueueLen = 64
)

type Options struct {
	OverlayHTML  []byte
	Bots         BotChecker
	Chat         ChatSender
	Now          func() time.Time
	DurationUnit time.Duration
	GapDuration  time.Duration
}

type Service struct {
	ctx   context.Context
	db    *sql.DB
	store *Store
	bus   *events.Bus
	opts  Options

	mu         sync.Mutex
	evalMu     sync.Mutex
	cfg        Settings
	extraGacha map[string]int
	bonusHooks []func(login, displayName, bonusReward string)
	toastCh    chan ToastEvent
}

func Register(ctx context.Context, mux *http.ServeMux, db *sql.DB, bus *events.Bus, botReg *bot.Service, opts Options) *Service {
	svc := NewService(ctx, db, bus, opts)
	svc.RegisterRoutes(mux)
	svc.Start(botReg)
	return svc
}

func NewService(ctx context.Context, db *sql.DB, bus *events.Bus, opts Options) *Service {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.DurationUnit <= 0 {
		opts.DurationUnit = time.Millisecond
	}
	if opts.GapDuration <= 0 {
		opts.GapDuration = 350 * time.Millisecond
	}
	store := NewStore(db)
	_ = store.SeedBuiltIns(ctx, opts.Now())
	cfg, _ := store.GetSettings(ctx)
	return &Service{
		ctx:        ctx,
		db:         db,
		store:      store,
		bus:        bus,
		opts:       opts,
		cfg:        NormalizeSettings(cfg),
		extraGacha: make(map[string]int),
		toastCh:    make(chan ToastEvent, maxToastQueueLen),
	}
}

func (s *Service) Start(botReg *bot.Service) {
	if botReg != nil {
		_ = botReg.RegisterBuiltin(bot.BuiltinCommand{
			Trigger:        "!achievements",
			Description:    "Показать открытые достижения зрителя (или @ника)",
			Group:          "achievements",
			Permission:     bot.RoleEveryone,
			CooldownGlobal: 3,
			CooldownUser:   8,
			Handler:        s.handleBotCommand,
		})
	}
	if s.bus != nil {
		ch, unsub := s.bus.Subscribe()
		go s.busLoop(s.ctx, ch, unsub)
	}
	go s.toastLoop(s.ctx)
}

func (s *Service) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

func (s *Service) UpdateSettings(ctx context.Context, in Settings) (Settings, error) {
	norm := NormalizeSettings(in)
	if err := s.store.SaveSettings(ctx, norm); err != nil {
		return Settings{}, err
	}
	s.mu.Lock()
	s.cfg = norm
	s.mu.Unlock()
	s.publishJSON("achievements.settings", norm)
	return norm, nil
}

func (s *Service) enqueueToast(ev ToastEvent) {
	select {
	case s.toastCh <- ev:
	default:
		// Drop oldest overflow silently so live ingestion never blocks.
	}
}

func (s *Service) toastLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-s.toastCh:
			s.publishJSON("achievements.unlock", ev)
			dur := time.Duration(ev.DurationMs) * s.opts.DurationUnit
			if dur < 0 {
				dur = 0
			}
			wait := dur + s.opts.GapDuration
			if wait <= 0 {
				continue
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (s *Service) busLoop(ctx context.Context, ch <-chan events.Event, unsub func()) {
	defer unsub()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			switch ev.Topic {
			case "chat":
				var msg chat.Message
				if err := json.Unmarshal([]byte(ev.Data), &msg); err != nil {
					continue
				}
				if msg.IsBot {
					continue
				}
				s.evaluateViewer(ctx, msg.Login, msg.Author, msg.Text, len(msg.Emotes), true)
			case "donation":
				var d donations.Donation
				if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
					continue
				}
				if d.IsTest || d.Excluded {
					continue
				}
				s.evaluateViewer(ctx, d.DonorName, d.DonorName, "", 0, true)
			case "channel.event":
				var ce donations.ChannelEvent
				if err := json.Unmarshal([]byte(ev.Data), &ce); err != nil {
					continue
				}
				if strings.EqualFold(ce.Type, "donation") || strings.TrimSpace(ce.User) == "" {
					continue
				}
				s.evaluateViewer(ctx, ce.User, ce.User, "", 0, true)
			}
		}
	}
}

func (s *Service) handleBotCommand(ctx context.Context, inv bot.Invocation) (string, error) {
	target := inv.Message.Login
	display := inv.Message.Author
	if len(inv.Args) > 0 && strings.TrimSpace(inv.Args[0]) != "" {
		raw := strings.TrimSpace(inv.Args[0])
		target = normalizeLogin(raw)
		display = strings.TrimPrefix(raw, "@")
	}
	if target == "" {
		target = normalizeLogin(display)
	}
	if display == "" {
		display = target
	}
	if target == "" {
		return "Не удалось определить зрителя.", nil
	}
	active := s.store.CountActiveViewers(ctx, s.opts.Bots)
	unlocks, err := s.store.ListViewerUnlocks(ctx, target, s.opts.Bots, active)
	if err != nil {
		return "Ошибка чтения достижений.", err
	}
	if len(unlocks) == 0 {
		return fmt.Sprintf("@%s пока не открыл(а) ни одного достижения.", display), nil
	}
	maxList := 5
	if len(unlocks) < maxList {
		maxList = len(unlocks)
	}
	parts := make([]string, 0, maxList)
	for i := 0; i < maxList; i++ {
		parts = append(parts, fmt.Sprintf("%s %s", unlocks[i].Icon, unlocks[i].Title))
	}
	return fmt.Sprintf("🏆 @%s — открыто %d: %s", display, len(unlocks), strings.Join(parts, ", ")), nil
}

func (s *Service) publishJSON(topic string, payload any) {
	if s.bus == nil {
		return
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	s.bus.Publish(events.Event{Topic: topic, Data: string(b)})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func readJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /overlay/achievements", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(s.opts.OverlayHTML)
	})
	mux.HandleFunc("GET /achievements", s.handleList)
	mux.HandleFunc("POST /achievements", s.handleCreate)
	mux.HandleFunc("PUT /achievements/{id}", s.handleUpdate)
	mux.HandleFunc("DELETE /achievements/{id}", s.handleDelete)
	mux.HandleFunc("POST /achievements/recalculate", s.handleRecalculate)
	mux.HandleFunc("GET /achievements/export", s.handleExport)
	mux.HandleFunc("GET /achievements/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /achievements/settings", s.handlePutSettings)
	mux.HandleFunc("POST /achievements/test", s.handleTest)
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	active := s.store.CountActiveViewers(ctx, s.opts.Bots)
	if viewer := normalizeLogin(r.URL.Query().Get("viewer")); viewer != "" {
		unlocks, err := s.store.ListViewerUnlocks(ctx, viewer, s.opts.Bots, active)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, ViewerSummary{
			Login:   viewer,
			Total:   len(unlocks),
			Unlocks: unlocks,
		})
		return
	}
	achs, err := s.store.ListAchievements(ctx, s.opts.Bots, active)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	recent, err := s.store.ListRecentUnlocks(ctx, 25, s.opts.Bots, active)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"activeViewers": active,
		"achievements":  achs,
		"recentUnlocks": recent,
		"settings":      s.Settings(),
	})
}

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) {
	var in Achievement
	if err := readJSON(r, &in); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	created, err := s.store.CreateAchievement(r.Context(), in, s.opts.Now())
	if err != nil {
		if errors.Is(err, ErrInvalidInput) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.publishJSON("achievements.updated", map[string]any{"created": created.ID})
	writeJSON(w, http.StatusCreated, created)
}

func (s *Service) handleUpdate(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	var in Achievement
	if err := readJSON(r, &in); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	updated, err := s.store.UpdateAchievement(r.Context(), id, in, s.opts.Now())
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, ErrInvalidInput):
			http.Error(w, err.Error(), http.StatusBadRequest)
		default:
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}
	s.publishJSON("achievements.updated", map[string]any{"updated": updated.ID})
	writeJSON(w, http.StatusOK, updated)
}

func (s *Service) handleDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	err := s.store.DeleteAchievement(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, ErrBuiltInProtected):
			http.Error(w, err.Error(), http.StatusConflict)
		default:
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}
	s.publishJSON("achievements.updated", map[string]any{"deleted": id})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) handleRecalculate(w http.ResponseWriter, r *http.Request) {
	res, err := s.Recalculate(r.Context())
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleExport(w http.ResponseWriter, r *http.Request) {
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "html" {
		raw, err := s.ExportHTML(r.Context())
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="achievements.html"`)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
		return
	}
	payload, err := s.BuildExport(r.Context())
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="achievements.json"`)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, payload)
}

func (s *Service) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.Settings())
}

func (s *Service) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var in Settings
	if err := readJSON(r, &in); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	saved, err := s.UpdateSettings(r.Context(), in)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Service) handleTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Icon        string `json:"icon"`
		Tier        string `json:"tier"`
		ViewerName  string `json:"viewerName"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(&req)
	}
	cfg := s.Settings()
	title := clampRunes(req.Title, maxTitleRunes)
	if title == "" {
		title = "Первое слово"
	}
	desc := clampRunes(req.Description, maxDescRunes)
	if desc == "" {
		desc = "Тестовое уведомление о получении достижения"
	}
	icon := clampRunes(req.Icon, maxIconRunes)
	if icon == "" {
		icon = "🏆"
	}
	tier := strings.ToLower(strings.TrimSpace(req.Tier))
	if !validTiers[tier] {
		tier = TierGold
	}
	viewer := clampRunes(req.ViewerName, 40)
	if viewer == "" {
		viewer = "ТестовыйЗритель"
	}
	ev := ToastEvent{
		AchievementID: "test",
		Title:         title,
		Description:   desc,
		Icon:          icon,
		Tier:          tier,
		ViewerName:    viewer,
		RarityPercent: 4.2,
		Position:      cfg.Position,
		DurationMs:    cfg.DurationMs,
		Sound:         cfg.Sound,
		Volume:        cfg.Volume,
		FontFamily:    cfg.FontFamily,
		AccentColor:   cfg.AccentColor,
		TextColor:     cfg.TextColor,
		BgColor:       cfg.BgColor,
		IsTest:        true,
	}
	s.enqueueToast(ev)
	writeJSON(w, http.StatusAccepted, ev)
}
