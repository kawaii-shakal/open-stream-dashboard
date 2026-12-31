package media

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/bot"
)

const (
	QuotePending  = "pending"
	QuoteApproved = "approved"
	QuoteRejected = "rejected"

	ModManual = "manual"
	ModAuto   = "auto"

	ActionMedia       = "media"
	ActionSaveQuote   = "save_quote"
	ActionRandomQuote = "random_quote"

	EntryMedia = "media"
	EntryQuote = "quote"

	QueueQueued    = "queued"
	QueuePlaying   = "playing"
	QueueCompleted = "completed"
	QueueSkipped   = "skipped"

	PresetClassic   = "classic"
	PresetCard      = "card"
	PresetSubtitles = "subtitles"
	PresetNeon      = "neon"
	PresetNote      = "note"
	PresetComic     = "comic"

	MaxAssetBytes     = 25 << 20
	MaxAssetFiles     = 100
	MaxQueueSize      = 100
	MinDurationMs     = 1500
	MaxDurationMs     = 60000
	DefaultDurationMs = 6000

	maxQuoteTextRunes = 400
	maxAuthorRunes    = 80
	maxSubmitterRunes = 80
	maxGameRunes      = 80
	maxNameRunes      = 80
	maxTemplateRunes  = 300
	maxRewardRunes    = 120
)

var (
	ErrInvalidInput     = errors.New("invalid media or quote input")
	ErrNotFound         = errors.New("item not found")
	ErrQuoteNotApproved = errors.New("quote is not approved")
	ErrNothingReplay    = errors.New("nothing to replay")
	ErrQueueFull        = errors.New("media queue is full")
	ErrScopeMissing     = errors.New("twitch scope channel:manage:redemptions is required")
	ErrAssetTooLarge    = errors.New("asset file exceeds limit")
	ErrInvalidAsset     = errors.New("invalid asset file")

	validAssetRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}\.(png|jpg|jpeg|gif|webp|webm|mp4|mp3|wav|ogg)$`)

	validPresets = map[string]bool{
		PresetClassic:   true,
		PresetCard:      true,
		PresetSubtitles: true,
		PresetNeon:      true,
		PresetNote:      true,
		PresetComic:     true,
	}

	validQuoteStatuses = map[string]bool{
		QuotePending:  true,
		QuoteApproved: true,
		QuoteRejected: true,
	}

	validActions = map[string]bool{
		ActionMedia:       true,
		ActionSaveQuote:   true,
		ActionRandomQuote: true,
	}
)

type Quote struct {
	ID        int64  `json:"id"`
	Text      string `json:"text"`
	Author    string `json:"author"`
	Submitter string `json:"submitter"`
	Game      string `json:"game"`
	Status    string `json:"status"`
	PlayCount int    `json:"playCount"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

type MediaItem struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	ActionKind   string  `json:"actionKind"`
	MediaURL     string  `json:"mediaUrl"`
	MediaKind    string  `json:"mediaKind"`
	SoundURL     string  `json:"soundUrl"`
	TextTemplate string  `json:"textTemplate"`
	Preset       string  `json:"preset"`
	DurationMs   int     `json:"durationMs"`
	Volume       float64 `json:"volume"`
	RewardID     string  `json:"rewardId"`
	RewardTitle  string  `json:"rewardTitle"`
	Enabled      bool    `json:"enabled"`
	PlayCount    int     `json:"playCount"`
	CreatedAt    string  `json:"createdAt"`
	UpdatedAt    string  `json:"updatedAt"`
}

type QueueEntry struct {
	ID         int64   `json:"id"`
	ItemType   string  `json:"itemType"`
	RefID      string  `json:"refId"`
	Title      string  `json:"title"`
	Body       string  `json:"body"`
	Author     string  `json:"author"`
	Submitter  string  `json:"submitter"`
	MediaURL   string  `json:"mediaUrl"`
	MediaKind  string  `json:"mediaKind"`
	SoundURL   string  `json:"soundUrl"`
	Preset     string  `json:"preset"`
	DurationMs int     `json:"durationMs"`
	Volume     float64 `json:"volume"`
	Status     string  `json:"status"`
	FreeReplay bool    `json:"freeReplay"`
	CreatedAt  string  `json:"createdAt"`
	PlayedAt   string  `json:"playedAt"`
}

type Settings struct {
	Enabled                bool    `json:"enabled"`
	DefaultPreset          string  `json:"defaultPreset"`
	QuoteModeration        string  `json:"quoteModeration"`
	QuoteCommandEnabled    bool    `json:"quoteCommandEnabled"`
	QuoteCommandRole       string  `json:"quoteCommandRole"`
	DefaultQuoteDurationMs int     `json:"defaultQuoteDurationMs"`
	DefaultVolume          float64 `json:"defaultVolume"`
	SaveQuoteRewardID      string  `json:"saveQuoteRewardId"`
	SaveQuoteRewardTitle   string  `json:"saveQuoteRewardTitle"`
	RandomQuoteRewardID    string  `json:"randomQuoteRewardId"`
	RandomQuoteRewardTitle string  `json:"randomQuoteRewardTitle"`
}

func DefaultSettings() Settings {
	return Settings{
		Enabled:                true,
		DefaultPreset:          PresetClassic,
		QuoteModeration:        ModManual,
		QuoteCommandEnabled:    true,
		QuoteCommandRole:       string(bot.RoleEveryone),
		DefaultQuoteDurationMs: DefaultDurationMs,
		DefaultVolume:          0.85,
	}
}

type QueueStatus struct {
	Paused             bool         `json:"paused"`
	Current            *QueueEntry  `json:"current"`
	Waiting            []QueueEntry `json:"waiting"`
	Recent             []QueueEntry `json:"recent"`
	HasReplay          bool         `json:"hasReplay"`
	PendingQuotes      int          `json:"pendingQuotes"`
	ScopeManageGranted bool         `json:"scopeManageGranted"`
	TwitchConnected    bool         `json:"twitchConnected"`
}

type AssetFile struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Kind      string `json:"kind"`
	SizeBytes int64  `json:"sizeBytes"`
}

type TwitchReward struct {
	ID                  string `json:"id"`
	Title               string `json:"title"`
	Cost                int    `json:"cost"`
	Prompt              string `json:"prompt"`
	IsUserInputRequired bool   `json:"isUserInputRequired"`
	IsEnabled           bool   `json:"isEnabled"`
}

type CreateRewardRequest struct {
	Title               string `json:"title"`
	Cost                int    `json:"cost"`
	Prompt              string `json:"prompt"`
	IsUserInputRequired bool   `json:"isUserInputRequired"`
	IsEnabled           *bool  `json:"isEnabled,omitempty"`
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

func NormalizePreset(raw string) string {
	p := strings.ToLower(strings.TrimSpace(raw))
	if validPresets[p] {
		return p
	}
	return PresetClassic
}

func NormalizeSettings(in Settings) Settings {
	out := in
	out.DefaultPreset = NormalizePreset(out.DefaultPreset)
	if strings.ToLower(strings.TrimSpace(out.QuoteModeration)) == ModAuto {
		out.QuoteModeration = ModAuto
	} else {
		out.QuoteModeration = ModManual
	}
	r := bot.Role(strings.ToLower(strings.TrimSpace(out.QuoteCommandRole)))
	if !bot.ValidRole(r) {
		r = bot.RoleEveryone
	}
	out.QuoteCommandRole = string(r)
	if out.DefaultQuoteDurationMs < MinDurationMs {
		out.DefaultQuoteDurationMs = DefaultDurationMs
	} else if out.DefaultQuoteDurationMs > MaxDurationMs {
		out.DefaultQuoteDurationMs = MaxDurationMs
	}
	if out.DefaultVolume < 0 {
		out.DefaultVolume = 0
	} else if out.DefaultVolume > 1 {
		out.DefaultVolume = 1
	}
	out.SaveQuoteRewardID = clampRunes(out.SaveQuoteRewardID, maxRewardRunes)
	out.SaveQuoteRewardTitle = clampRunes(out.SaveQuoteRewardTitle, maxRewardRunes)
	out.RandomQuoteRewardID = clampRunes(out.RandomQuoteRewardID, maxRewardRunes)
	out.RandomQuoteRewardTitle = clampRunes(out.RandomQuoteRewardTitle, maxRewardRunes)
	return out
}

func AssetKindForExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return "image"
	case ".webm", ".mp4":
		return "video"
	case ".mp3", ".wav", ".ogg":
		return "audio"
	default:
		return ""
	}
}

func IsValidAssetName(name string) bool {
	return validAssetRE.MatchString(name)
}

func AssetURLFor(name string) (url, kind string) {
	clean := strings.ToLower(strings.TrimSpace(name))
	if !IsValidAssetName(clean) {
		return "", ""
	}
	return "/media/assets/" + clean, AssetKindForExt(filepath.Ext(clean))
}

func normalizeAssetURL(raw string, wantAudio bool) (url, kind string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	if strings.HasPrefix(s, "/media/assets/") {
		name := strings.TrimPrefix(s, "/media/assets/")
		u, k := AssetURLFor(name)
		if u == "" || (wantAudio && k != "audio") || (!wantAudio && k == "audio") {
			return "", ""
		}
		return u, k
	}
	u, k := AssetURLFor(s)
	if u == "" || (wantAudio && k != "audio") || (!wantAudio && k == "audio") {
		return "", ""
	}
	return u, k
}

func ExpandTemplate(tmpl, user, input, title string) string {
	repl := strings.NewReplacer(
		"{user}", strings.TrimSpace(user),
		"{input}", strings.TrimSpace(input),
		"{title}", strings.TrimSpace(title),
	)
	return strings.TrimSpace(repl.Replace(tmpl))
}
