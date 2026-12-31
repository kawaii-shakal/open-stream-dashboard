package achievements

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	CondChatMessages     = "chat_messages"
	CondChatDays         = "chat_days"
	CondChatFirst        = "chat_first"
	CondChatLength       = "chat_length"
	CondChatEmotes       = "chat_emotes"
	CondChatKeyword      = "chat_keyword"
	CondDonationsCount   = "donations_count"
	CondDonationsTotal   = "donations_total"
	CondDonationSingle   = "donation_single"
	CondSubsCount        = "subs_count"
	CondGiftsGiven       = "gifts_given"
	CondBitsTotal        = "bits_total"
	CondRaidsCount       = "raids_count"
	CondRaidViewers      = "raid_viewers"
	CondFollows          = "follows"
	CondRedemptionsCount = "redemptions_count"
	CondGachaPulls       = "gacha_pulls"

	TierBronze = "bronze"
	TierSilver = "silver"
	TierGold   = "gold"

	PosTopLeft     = "top-left"
	PosTopRight    = "top-right"
	PosBottomLeft  = "bottom-left"
	PosBottomRight = "bottom-right"

	SoundNone    = "none"
	SoundChime   = "chime"
	SoundBell    = "bell"
	SoundGong    = "gong"
	SoundFanfare = "fanfare"
	SoundLevelUp = "levelup"

	FontSystem  = "system"
	FontDisplay = "display"
	FontSerif   = "serif"
	FontMono    = "mono"

	MinDurationMs     = 2000
	MaxDurationMs     = 20000
	DefaultDurationMs = 5500

	maxTitleRunes   = 80
	maxDescRunes    = 220
	maxIconRunes    = 16
	maxKeywordRunes = 64
	maxBonusRunes   = 120
	maxAnnounceLen  = 240
)

var (
	ErrInvalidInput     = errors.New("invalid achievement input")
	ErrNotFound         = errors.New("achievement not found")
	ErrBuiltInProtected = errors.New("built-in achievement cannot be deleted")

	hexColorRE = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

	validConditions = map[string]bool{
		CondChatMessages:     true,
		CondChatDays:         true,
		CondChatFirst:        true,
		CondChatLength:       true,
		CondChatEmotes:       true,
		CondChatKeyword:      true,
		CondDonationsCount:   true,
		CondDonationsTotal:   true,
		CondDonationSingle:   true,
		CondSubsCount:        true,
		CondGiftsGiven:       true,
		CondBitsTotal:        true,
		CondRaidsCount:       true,
		CondRaidViewers:      true,
		CondFollows:          true,
		CondRedemptionsCount: true,
		CondGachaPulls:       true,
	}

	validTiers = map[string]bool{
		TierBronze: true,
		TierSilver: true,
		TierGold:   true,
	}

	validPositions = map[string]bool{
		PosTopLeft:     true,
		PosTopRight:    true,
		PosBottomLeft:  true,
		PosBottomRight: true,
	}

	validSounds = map[string]bool{
		SoundNone:    true,
		SoundChime:   true,
		SoundBell:    true,
		SoundGong:    true,
		SoundFanfare: true,
		SoundLevelUp: true,
	}

	validFonts = map[string]bool{
		FontSystem:  true,
		FontDisplay: true,
		FontSerif:   true,
		FontMono:    true,
	}
)

type Achievement struct {
	ID            string  `json:"id"`
	Title         string  `json:"title"`
	Description   string  `json:"description"`
	Icon          string  `json:"icon"`
	ConditionType string  `json:"conditionType"`
	Threshold     float64 `json:"threshold"`
	Keyword       string  `json:"keyword,omitempty"`
	Tier          string  `json:"tier"`
	Secret        bool    `json:"secret"`
	BonusReward   string  `json:"bonusReward,omitempty"`
	Enabled       bool    `json:"enabled"`
	BuiltIn       bool    `json:"builtIn"`
	UnlockedCount int     `json:"unlockedCount"`
	RarityPercent float64 `json:"rarityPercent"`
	CreatedAt     string  `json:"createdAt,omitempty"`
	UpdatedAt     string  `json:"updatedAt,omitempty"`
}

type ViewerUnlock struct {
	AchievementID string  `json:"achievementId"`
	Title         string  `json:"title"`
	Description   string  `json:"description"`
	Icon          string  `json:"icon"`
	Tier          string  `json:"tier"`
	Secret        bool    `json:"secret"`
	ViewerLogin   string  `json:"viewerLogin"`
	ViewerName    string  `json:"viewerName"`
	Progress      float64 `json:"progress"`
	RarityPercent float64 `json:"rarityPercent"`
	UnlockedAt    string  `json:"unlockedAt"`
}

type Settings struct {
	Enabled          bool    `json:"enabled"`
	Position         string  `json:"position"`
	DurationMs       int     `json:"durationMs"`
	Sound            string  `json:"sound"`
	Volume           float64 `json:"volume"`
	FontFamily       string  `json:"fontFamily"`
	AccentColor      string  `json:"accentColor"`
	TextColor        string  `json:"textColor"`
	BgColor          string  `json:"bgColor"`
	AnnounceChat     bool    `json:"announceChat"`
	AnnounceTemplate string  `json:"announceTemplate"`
}

func DefaultSettings() Settings {
	return Settings{
		Enabled:          true,
		Position:         PosBottomRight,
		DurationMs:       DefaultDurationMs,
		Sound:            SoundLevelUp,
		Volume:           0.75,
		FontFamily:       FontSystem,
		AccentColor:      "#abf2d0",
		TextColor:        "#f2eff8",
		BgColor:          "#15141e",
		AnnounceChat:     false,
		AnnounceTemplate: "🏆 {user} открыл достижение «{title}» ({rarity}% зрителей)!",
	}
}

type ToastEvent struct {
	AchievementID string  `json:"achievementId"`
	Title         string  `json:"title"`
	Description   string  `json:"description"`
	Icon          string  `json:"icon"`
	Tier          string  `json:"tier"`
	Secret        bool    `json:"secret"`
	ViewerName    string  `json:"viewerName"`
	RarityPercent float64 `json:"rarityPercent"`
	BonusReward   string  `json:"bonusReward,omitempty"`
	Position      string  `json:"position"`
	DurationMs    int     `json:"durationMs"`
	Sound         string  `json:"sound"`
	Volume        float64 `json:"volume"`
	FontFamily    string  `json:"fontFamily"`
	AccentColor   string  `json:"accentColor"`
	TextColor     string  `json:"textColor"`
	BgColor       string  `json:"bgColor"`
	IsTest        bool    `json:"isTest,omitempty"`
}

type RecalculateResult struct {
	ActiveViewers  int `json:"activeViewers"`
	EvaluatedRules int `json:"evaluatedRules"`
	NewUnlocks     int `json:"newUnlocks"`
	PurgedBots     int `json:"purgedBots"`
}

type ViewerSummary struct {
	Login   string         `json:"login"`
	Total   int            `json:"total"`
	Unlocks []ViewerUnlock `json:"unlocks"`
}

func ValidCondition(c string) bool {
	return validConditions[strings.ToLower(strings.TrimSpace(c))]
}

func normalizeLogin(raw string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func clampRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

func normalizeHex(raw, fallback string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if hexColorRE.MatchString(s) {
		return s
	}
	return fallback
}

func NormalizeSettings(in Settings) Settings {
	def := DefaultSettings()
	out := in
	pos := strings.ToLower(strings.TrimSpace(out.Position))
	if validPositions[pos] {
		out.Position = pos
	} else {
		out.Position = def.Position
	}
	if out.DurationMs < MinDurationMs {
		out.DurationMs = def.DurationMs
	} else if out.DurationMs > MaxDurationMs {
		out.DurationMs = MaxDurationMs
	}
	snd := strings.ToLower(strings.TrimSpace(out.Sound))
	if validSounds[snd] {
		out.Sound = snd
	} else {
		out.Sound = def.Sound
	}
	if out.Volume < 0 {
		out.Volume = 0
	} else if out.Volume > 1 {
		out.Volume = 1
	}
	fn := strings.ToLower(strings.TrimSpace(out.FontFamily))
	if validFonts[fn] {
		out.FontFamily = fn
	} else {
		out.FontFamily = def.FontFamily
	}
	out.AccentColor = normalizeHex(out.AccentColor, def.AccentColor)
	out.TextColor = normalizeHex(out.TextColor, def.TextColor)
	out.BgColor = normalizeHex(out.BgColor, def.BgColor)
	tmpl := clampRunes(out.AnnounceTemplate, maxAnnounceLen)
	if tmpl == "" || hasControlChar(tmpl) {
		tmpl = def.AnnounceTemplate
	}
	out.AnnounceTemplate = tmpl
	return out
}

func NormalizeAchievement(in Achievement) (Achievement, error) {
	out := in
	out.Title = clampRunes(out.Title, maxTitleRunes)
	if out.Title == "" || hasControlChar(out.Title) {
		return Achievement{}, fmt.Errorf("%w: invalid title", ErrInvalidInput)
	}
	out.Description = clampRunes(out.Description, maxDescRunes)
	if hasControlChar(out.Description) {
		return Achievement{}, fmt.Errorf("%w: invalid description", ErrInvalidInput)
	}
	out.Icon = clampRunes(out.Icon, maxIconRunes)
	if out.Icon == "" {
		out.Icon = "🏆"
	}
	out.ConditionType = strings.ToLower(strings.TrimSpace(out.ConditionType))
	if !validConditions[out.ConditionType] {
		return Achievement{}, fmt.Errorf("%w: invalid conditionType %q", ErrInvalidInput, out.ConditionType)
	}
	if out.Threshold <= 0 {
		out.Threshold = 1
	}
	out.Keyword = strings.ToLower(clampRunes(out.Keyword, maxKeywordRunes))
	if out.ConditionType == CondChatKeyword && out.Keyword == "" {
		return Achievement{}, fmt.Errorf("%w: keyword is required for chat_keyword", ErrInvalidInput)
	}
	if hasControlChar(out.Keyword) {
		return Achievement{}, fmt.Errorf("%w: invalid keyword", ErrInvalidInput)
	}
	out.Tier = strings.ToLower(strings.TrimSpace(out.Tier))
	if !validTiers[out.Tier] {
		out.Tier = TierBronze
	}
	out.BonusReward = clampRunes(out.BonusReward, maxBonusRunes)
	if hasControlChar(out.BonusReward) {
		return Achievement{}, fmt.Errorf("%w: invalid bonusReward", ErrInvalidInput)
	}
	return out, nil
}

func ExpandAnnounce(tmpl, user, title, tier string, rarity float64) string {
	r := strings.NewReplacer(
		"{user}", strings.TrimSpace(user),
		"{title}", strings.TrimSpace(title),
		"{tier}", strings.TrimSpace(tier),
		"{rarity}", fmt.Sprintf("%.1f", rarity),
	)
	return strings.TrimSpace(r.Replace(tmpl))
}
