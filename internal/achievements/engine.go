package achievements

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/credits"
)

type BotChecker interface {
	IsBot(login string) bool
}

type ChatSender interface {
	SendMessage(text string) bool
}

func isExcludedLogin(login string, bots BotChecker) bool {
	nl := normalizeLogin(login)
	if nl == "" {
		return true
	}
	if bots != nil && bots.IsBot(nl) {
		return true
	}
	return false
}

type ViewerMetrics struct {
	Login            string
	DisplayName      string
	ChatMessages     int
	ChatDays         int
	ChatFirst        int
	MaxChatLength    int
	ChatEmotes       int
	Keywords         map[string]bool
	DonationsCount   int
	DonationsTotal   float64
	DonationSingle   float64
	SubsCount        int
	GiftsGiven       int
	BitsTotal        float64
	RaidsCount       int
	MaxRaidViewers   int
	Follows          int
	RedemptionsCount int
	GachaPulls       int
	daysSet          map[string]struct{}
}

func newViewerMetrics(login, display string) *ViewerMetrics {
	disp := strings.TrimSpace(display)
	if disp == "" {
		disp = login
	}
	return &ViewerMetrics{
		Login:       login,
		DisplayName: disp,
		Keywords:    make(map[string]bool),
		daysSet:     make(map[string]struct{}),
	}
}

func (m *ViewerMetrics) touchName(display string) {
	if d := strings.TrimSpace(display); d != "" {
		m.DisplayName = d
	}
}

func countEmotesJSON(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return 0
	}
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		return 0
	}
	return len(arr)
}

func parseEventFloat(raw string) float64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func extractKeywords(achs []Achievement) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, a := range achs {
		if !a.Enabled || a.ConditionType != CondChatKeyword {
			continue
		}
		kw := strings.ToLower(strings.TrimSpace(a.Keyword))
		if kw == "" {
			continue
		}
		if _, ok := seen[kw]; !ok {
			seen[kw] = struct{}{}
			out = append(out, kw)
		}
	}
	return out
}

func recordKeywords(m *ViewerMetrics, text string, keywords []string) {
	if len(keywords) == 0 || text == "" {
		return
	}
	lower := strings.ToLower(text)
	for _, kw := range keywords {
		if strings.Contains(lower, kw) {
			m.Keywords[kw] = true
		}
	}
}

func tableExists(ctx context.Context, db *sql.DB, name string) bool {
	var ok int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&ok)
	return err == nil && ok == 1
}

func collectAllMetrics(ctx context.Context, db *sql.DB, bots BotChecker, keywords []string, extraGacha map[string]int) (map[string]*ViewerMetrics, error) {
	out := make(map[string]*ViewerMetrics)
	get := func(rawLogin, display string) *ViewerMetrics {
		login := normalizeLogin(rawLogin)
		if login == "" {
			login = normalizeLogin(display)
		}
		if isExcludedLogin(login, bots) {
			return nil
		}
		m, ok := out[login]
		if !ok {
			m = newViewerMetrics(login, display)
			out[login] = m
		} else {
			m.touchName(display)
		}
		return m
	}

	// 1. Chat messages (ordered ascending to detect earliest message of each day).
	chatRows, err := db.QueryContext(ctx, `
		SELECT author, login, text, emotes_json, timestamp
		FROM chat_messages
		WHERE deleted = 0
		ORDER BY timestamp ASC, seq ASC
	`)
	if err != nil {
		return nil, err
	}
	seenDay := make(map[string]bool)
	for chatRows.Next() {
		var author, login, text, emotesJSON, ts string
		if err := chatRows.Scan(&author, &login, &text, &emotesJSON, &ts); err != nil {
			_ = chatRows.Close()
			return nil, err
		}
		m := get(login, author)
		if m == nil {
			continue
		}
		m.ChatMessages++
		if len(ts) >= 10 {
			day := ts[:10]
			m.daysSet[day] = struct{}{}
			if !seenDay[day] {
				seenDay[day] = true
				m.ChatFirst++
			}
		}
		if rlen := utf8.RuneCountInString(text); rlen > m.MaxChatLength {
			m.MaxChatLength = rlen
		}
		m.ChatEmotes += countEmotesJSON(emotesJSON)
		recordKeywords(m, text, keywords)
	}
	if err := chatRows.Close(); err != nil {
		return nil, err
	}
	if err := chatRows.Err(); err != nil {
		return nil, err
	}

	// 2. Donations (excluding tests and curated exclusions).
	donRows, err := db.QueryContext(ctx, `
		SELECT donor_name, amount, amount_base
		FROM donations
		WHERE is_test = 0 AND excluded = 0
	`)
	if err != nil {
		return nil, err
	}
	for donRows.Next() {
		var donorName string
		var amount, amountBase float64
		if err := donRows.Scan(&donorName, &amount, &amountBase); err != nil {
			_ = donRows.Close()
			return nil, err
		}
		m := get(donorName, donorName)
		if m == nil {
			continue
		}
		val := amountBase
		if val <= 0 {
			val = amount
		}
		if val < 0 {
			val = 0
		}
		m.DonationsCount++
		m.DonationsTotal += val
		if val > m.DonationSingle {
			m.DonationSingle = val
		}
	}
	if err := donRows.Close(); err != nil {
		return nil, err
	}
	if err := donRows.Err(); err != nil {
		return nil, err
	}

	// 3. Channel events (subs, gift subs, bits, raids, follows, redemptions).
	evRows, err := db.QueryContext(ctx, `
		SELECT event_type, user_login, user_name, amount, viewers
		FROM channel_events
		WHERE is_test = 0
	`)
	if err != nil {
		return nil, err
	}
	for evRows.Next() {
		var evType, userLogin, userName, amount string
		var viewers int
		if err := evRows.Scan(&evType, &userLogin, &userName, &amount, &viewers); err != nil {
			_ = evRows.Close()
			return nil, err
		}
		m := get(userLogin, userName)
		if m == nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(evType)) {
		case "sub", "resub":
			m.SubsCount++
		case "gift_sub":
			n := int(parseEventFloat(amount))
			if n <= 0 {
				n = 1
			}
			m.GiftsGiven += n
		case "bits":
			m.BitsTotal += parseEventFloat(amount)
		case "raid":
			m.RaidsCount++
			if viewers > m.MaxRaidViewers {
				m.MaxRaidViewers = viewers
			}
		case "follow":
			m.Follows++
		case "redemption":
			m.RedemptionsCount++
		}
	}
	if err := evRows.Close(); err != nil {
		return nil, err
	}
	if err := evRows.Err(); err != nil {
		return nil, err
	}

	// 4. Optional gacha pulls table (populated in Phase 4.3).
	if tableExists(ctx, db, "gacha_pulls") {
		gRows, gErr := db.QueryContext(ctx, `SELECT viewer_login, viewer_name FROM gacha_pulls`)
		if gErr == nil {
			for gRows.Next() {
				var gLogin, gName string
				if err := gRows.Scan(&gLogin, &gName); err == nil {
					if m := get(gLogin, gName); m != nil {
						m.GachaPulls++
					}
				}
			}
			_ = gRows.Close()
		}
	}

	// Apply in-memory gacha pull counters (for Phase 4.3 hook calls before/without table).
	for rawLogin, cnt := range extraGacha {
		if cnt <= 0 {
			continue
		}
		if m := get(rawLogin, rawLogin); m != nil {
			m.GachaPulls += cnt
		}
	}

	for _, m := range out {
		m.ChatDays = len(m.daysSet)
	}
	return out, nil
}

func metricForCondition(m *ViewerMetrics, ach Achievement) float64 {
	if m == nil {
		return 0
	}
	switch ach.ConditionType {
	case CondChatMessages:
		return float64(m.ChatMessages)
	case CondChatDays:
		return float64(m.ChatDays)
	case CondChatFirst:
		return float64(m.ChatFirst)
	case CondChatLength:
		return float64(m.MaxChatLength)
	case CondChatEmotes:
		return float64(m.ChatEmotes)
	case CondChatKeyword:
		kw := strings.ToLower(strings.TrimSpace(ach.Keyword))
		if kw != "" && m.Keywords[kw] {
			return 1
		}
		return 0
	case CondDonationsCount:
		return float64(m.DonationsCount)
	case CondDonationsTotal:
		return m.DonationsTotal
	case CondDonationSingle:
		return m.DonationSingle
	case CondSubsCount:
		return float64(m.SubsCount)
	case CondGiftsGiven:
		return float64(m.GiftsGiven)
	case CondBitsTotal:
		return m.BitsTotal
	case CondRaidsCount:
		return float64(m.RaidsCount)
	case CondRaidViewers:
		return float64(m.MaxRaidViewers)
	case CondFollows:
		return float64(m.Follows)
	case CondRedemptionsCount:
		return float64(m.RedemptionsCount)
	case CondGachaPulls:
		return float64(m.GachaPulls)
	default:
		return 0
	}
}

func (s *Service) extraGachaSnapshot() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.extraGacha) == 0 {
		return nil
	}
	cp := make(map[string]int, len(s.extraGacha))
	for k, v := range s.extraGacha {
		cp[k] = v
	}
	return cp
}

// Recalculate purges bot unlocks, evaluates all enabled rules against stored SQLite history,
// and quietly inserts newly earned achievements without spamming overlay toasts or chat.
func (s *Service) Recalculate(ctx context.Context) (RecalculateResult, error) {
	s.evalMu.Lock()
	defer s.evalMu.Unlock()

	purged, err := s.store.PurgeBotUnlocks(ctx, s.opts.Bots)
	if err != nil {
		return RecalculateResult{}, err
	}
	active := s.store.CountActiveViewers(ctx, s.opts.Bots)
	achs, err := s.store.ListAchievements(ctx, s.opts.Bots, active)
	if err != nil {
		return RecalculateResult{}, err
	}
	keywords := extractKeywords(achs)
	metrics, err := collectAllMetrics(ctx, s.db, s.opts.Bots, keywords, s.extraGachaSnapshot())
	if err != nil {
		return RecalculateResult{}, err
	}

	now := s.opts.Now()
	evaluated := 0
	newUnlocks := 0
	for _, a := range achs {
		if !a.Enabled {
			continue
		}
		evaluated++
		threshold := a.Threshold
		if threshold <= 0 {
			threshold = 1
		}
		for _, m := range metrics {
			val := metricForCondition(m, a)
			if val < threshold {
				continue
			}
			granted, err := s.store.GrantUnlock(ctx, a.ID, m.Login, m.DisplayName, val, now)
			if err != nil {
				return RecalculateResult{}, err
			}
			if granted {
				newUnlocks++
			}
		}
	}

	res := RecalculateResult{
		ActiveViewers:  len(metrics),
		EvaluatedRules: evaluated,
		NewUnlocks:     newUnlocks,
		PurgedBots:     purged,
	}
	if s.store.CountActiveViewers(ctx, s.opts.Bots) > res.ActiveViewers {
		res.ActiveViewers = s.store.CountActiveViewers(ctx, s.opts.Bots)
	}
	s.publishJSON("achievements.updated", res)
	return res, nil
}

// evaluateViewer checks all enabled achievements for a single non-bot viewer and emits
// toasts/chat announcements/bonus hooks for newly unlocked achievements.
func (s *Service) evaluateViewer(ctx context.Context, rawLogin, displayName string, liveMessage string, liveEmotes int, announce bool) []ViewerUnlock {
	login := normalizeLogin(rawLogin)
	if login == "" {
		login = normalizeLogin(displayName)
	}
	if isExcludedLogin(login, s.opts.Bots) {
		return nil
	}

	s.evalMu.Lock()
	active := s.store.CountActiveViewers(ctx, s.opts.Bots)
	achs, err := s.store.ListAchievements(ctx, s.opts.Bots, active)
	if err != nil {
		s.evalMu.Unlock()
		return nil
	}
	keywords := extractKeywords(achs)
	all, err := collectAllMetrics(ctx, s.db, s.opts.Bots, keywords, s.extraGachaSnapshot())
	if err != nil {
		s.evalMu.Unlock()
		return nil
	}
	m := all[login]
	if m == nil {
		m = newViewerMetrics(login, displayName)
	} else {
		m.touchName(displayName)
	}
	// If a live chat message arrived before persistence (e.g. demo/test bus events), include it conservatively.
	if liveMessage != "" {
		if m.ChatMessages == 0 {
			m.ChatMessages = 1
		}
		if m.ChatDays == 0 {
			m.ChatDays = 1
		}
		if rlen := utf8.RuneCountInString(liveMessage); rlen > m.MaxChatLength {
			m.MaxChatLength = rlen
		}
		if liveEmotes > 0 && m.ChatEmotes < liveEmotes {
			m.ChatEmotes = liveEmotes
		}
		recordKeywords(m, liveMessage, keywords)
	}

	now := s.opts.Now()
	cfg := s.Settings()
	var unlocked []ViewerUnlock
	type unlockEmit struct {
		ach    Achievement
		unlock ViewerUnlock
	}
	var emits []unlockEmit

	newActive := active
	if len(all) > newActive {
		newActive = len(all)
	}
	if newActive <= 0 {
		newActive = 1
	}

	for _, a := range achs {
		if !a.Enabled {
			continue
		}
		threshold := a.Threshold
		if threshold <= 0 {
			threshold = 1
		}
		val := metricForCondition(m, a)
		if val < threshold {
			continue
		}
		granted, err := s.store.GrantUnlock(ctx, a.ID, m.Login, m.DisplayName, val, now)
		if err != nil || !granted {
			continue
		}
		rarity := rarityPct(a.UnlockedCount+1, newActive)
		u := ViewerUnlock{
			AchievementID: a.ID,
			Title:         a.Title,
			Description:   a.Description,
			Icon:          a.Icon,
			Tier:          a.Tier,
			Secret:        a.Secret,
			ViewerLogin:   m.Login,
			ViewerName:    m.DisplayName,
			Progress:      val,
			RarityPercent: rarity,
			UnlockedAt:    now.UTC().Format(time.RFC3339),
		}
		unlocked = append(unlocked, u)
		emits = append(emits, unlockEmit{ach: a, unlock: u})
	}
	s.evalMu.Unlock()

	if len(emits) == 0 {
		return nil
	}

	s.mu.Lock()
	hooks := append([]func(login, displayName, bonusReward string){}, s.bonusHooks...)
	s.mu.Unlock()

	for _, em := range emits {
		if announce && cfg.Enabled {
			s.enqueueToast(ToastEvent{
				AchievementID: em.ach.ID,
				Title:         em.ach.Title,
				Description:   em.ach.Description,
				Icon:          em.ach.Icon,
				Tier:          em.ach.Tier,
				Secret:        em.ach.Secret,
				ViewerName:    em.unlock.ViewerName,
				RarityPercent: em.unlock.RarityPercent,
				BonusReward:   em.ach.BonusReward,
				Position:      cfg.Position,
				DurationMs:    cfg.DurationMs,
				Sound:         cfg.Sound,
				Volume:        cfg.Volume,
				FontFamily:    cfg.FontFamily,
				AccentColor:   cfg.AccentColor,
				TextColor:     cfg.TextColor,
				BgColor:       cfg.BgColor,
			})
		}
		if announce && cfg.AnnounceChat && s.opts.Chat != nil {
			msg := ExpandAnnounce(cfg.AnnounceTemplate, em.unlock.ViewerName, em.ach.Title, em.ach.Tier, em.unlock.RarityPercent)
			if msg != "" {
				s.opts.Chat.SendMessage(msg)
			}
		}
		if em.ach.BonusReward != "" {
			for _, fn := range hooks {
				fn(em.unlock.ViewerLogin, em.unlock.ViewerName, em.ach.BonusReward)
			}
		}
	}
	s.publishJSON("achievements.updated", map[string]any{"newUnlocks": len(emits)})
	return unlocked
}

// RecordGachaPull records a gacha pull for Phase 4.3 integration and evaluates achievements.
func (s *Service) RecordGachaPull(ctx context.Context, login, displayName string) []ViewerUnlock {
	nl := normalizeLogin(login)
	if nl == "" {
		nl = normalizeLogin(displayName)
	}
	if isExcludedLogin(nl, s.opts.Bots) {
		return nil
	}
	s.mu.Lock()
	s.extraGacha[nl]++
	s.mu.Unlock()
	return s.evaluateViewer(ctx, nl, displayName, "", 0, true)
}

// OnBonusReward registers a listener invoked whenever a newly unlocked achievement specifies bonusReward.
func (s *Service) OnBonusReward(fn func(login, displayName, bonusReward string)) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.bonusHooks = append(s.bonusHooks, fn)
	s.mu.Unlock()
}

// CreditsSection implements credits.ExtraSectionProvider for Phase 3.4 end-of-stream credits.
func (s *Service) CreditsSection(ctx context.Context, sectionID string, since time.Time, limit int) []credits.CreditItem {
	if sectionID != credits.SecAchievements {
		return nil
	}
	if limit <= 0 {
		limit = 25
	}
	unlocks, err := s.store.ListUnlocksSince(ctx, since, 500, s.opts.Bots)
	if err != nil || len(unlocks) == 0 {
		return nil
	}
	type agg struct {
		name   string
		count  int
		latest string
		sample string
	}
	byViewer := make(map[string]*agg)
	for _, u := range unlocks {
		a, ok := byViewer[u.ViewerLogin]
		if !ok {
			a = &agg{
				name:   u.ViewerName,
				latest: u.UnlockedAt,
				sample: u.Title,
			}
			byViewer[u.ViewerLogin] = a
		}
		a.count++
		if u.UnlockedAt > a.latest {
			a.latest = u.UnlockedAt
			a.sample = u.Title
		}
	}
	items := make([]credits.CreditItem, 0, len(byViewer))
	for _, a := range byViewer {
		detail := fmt.Sprintf("%d дост. · %s", a.count, a.sample)
		items = append(items, credits.CreditItem{
			Name:   a.name,
			Detail: detail,
			Metric: float64(a.count),
			At:     a.latest,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Metric != items[j].Metric {
			return items[i].Metric > items[j].Metric
		}
		if items[i].At != items[j].At {
			return items[i].At > items[j].At
		}
		return items[i].Name < items[j].Name
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return items
}
