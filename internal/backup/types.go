package backup

import (
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	FormatVersion = 1

	DefaultMaxAutoBackups  = 10
	DefaultAutoInterval    = 24 * time.Hour
	DefaultAutoInitialWait = 2 * time.Minute

	KindManual     = "manual"
	KindPortable   = "portable"
	KindAuto       = "auto"
	KindPreRestore = "pre_restore"

	MaxArchiveBytes      = 256 << 20
	MaxUncompressedBytes = 512 << 20
	MaxEntryBytes        = 50 << 20
	MaxArchiveFiles      = 2000
	maxNoteRunes         = 160
)

var (
	ErrInvalidInput     = errors.New("invalid backup input")
	ErrNotFound         = errors.New("backup not found")
	ErrInvalidArchive   = errors.New("invalid backup archive")
	ErrChecksumMismatch = errors.New("backup checksum mismatch")
	ErrSchemaTooNew     = errors.New("backup schema version is newer than supported")

	validBackupIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,80}$`)
)

type SectionInfo struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	Tables      []string `json:"tables,omitempty"`
	AssetDir    string   `json:"assetDir,omitempty"`
}

var allSections = []SectionInfo{
	{
		ID:          "settings",
		Label:       "Основные настройки и экраны чата",
		Description: "Размер шрифта, режим интерфейса, фильтр ботов и настройки экранов чата",
		Tables:      []string{"settings", "chat_screens"},
	},
	{
		ID:          "chat_history",
		Label:       "История чата",
		Description: "Сохранённые сообщения чата (до 10 000 записей)",
		Tables:      []string{"chat_messages"},
	},
	{
		ID:          "bot",
		Label:       "Чат-бот",
		Description: "Команды, таймеры и автоответы на события",
		Tables:      []string{"bot_commands", "bot_timers", "bot_event_replies"},
	},
	{
		ID:          "tts",
		Label:       "Озвучка (TTS)",
		Description: "Настройки движков озвучки и мут-лист пользователей",
		Tables:      []string{"tts_settings", "tts_bans"},
	},
	{
		ID:          "donations",
		Label:       "Донаты и события",
		Description: "Провайдеры, история донатов, события Twitch, алиасы, флаги и сессии стримов",
		Tables:      []string{"donation_providers", "donations", "channel_events", "donor_aliases", "donor_flags", "manual_streams"},
	},
	{
		ID:          "alerts_and_widgets",
		Label:       "Оповещения, сбор и топы",
		Description: "Правила оповещений, цель сбора средств и виджеты статистики донатов",
		Tables:      []string{"alert_rules", "goal_settings", "donate_stat_widgets"},
	},
	{
		ID:          "obs",
		Label:       "Профили OBS",
		Description: "Подключения OBS WebSocket v5 и пути профилей",
		Tables:      []string{"obs_profiles"},
	},
	{
		ID:          "counters",
		Label:       "Счётчики, таймеры и сабатон",
		Description: "Счётчики, привязки к событиям и журнал изменений",
		Tables:      []string{"counters", "counter_bindings", "counter_log"},
	},
	{
		ID:          "overlays",
		Label:       "Спец-оверлеи, титры и опросы",
		Description: "Таймер завершения, рейд, настройки титров и опросов/предсказаний",
		Tables:      []string{"special_overlay_settings", "credits_settings", "polls_settings"},
	},
	{
		ID:          "media_quotes",
		Label:       "Цитатник и медиа-очередь",
		Description: "Цитаты, привязанные медиа-элементы и история воспроизведения очереди",
		Tables:      []string{"quotes", "media_items", "media_queue"},
	},
	{
		ID:          "achievements",
		Label:       "Достижения зрителей",
		Description: "Каталог достижений и разблокировки зрителей",
		Tables:      []string{"achievements", "viewer_achievements"},
	},
	{
		ID:          "themes",
		Label:       "Пользовательские темы",
		Description: "Загруженные ZIP-темы для чата, сбора, счётчиков и опросов",
		AssetDir:    "themes",
	},
	{
		ID:          "media",
		Label:       "Загруженные медиафайлы",
		Description: "Локальные картинки, видео и звуки для оповещений, счётчиков, спец-оверлеев и титров",
		AssetDir:    "media",
	},
}

var sectionSecretBucket = map[string]string{
	"settings":  "twitch",
	"tts":       "tts_yandex",
	"donations": "donations",
	"obs":       "obs",
}

func AllSections() []SectionInfo {
	out := make([]SectionInfo, len(allSections))
	for i, s := range allSections {
		cp := s
		if s.Tables != nil {
			cp.Tables = append([]string(nil), s.Tables...)
		}
		out[i] = cp
	}
	return out
}

func SectionByID(id string) (SectionInfo, bool) {
	want := strings.ToLower(strings.TrimSpace(id))
	for _, s := range allSections {
		if s.ID == want {
			cp := s
			if s.Tables != nil {
				cp.Tables = append([]string(nil), s.Tables...)
			}
			return cp, true
		}
	}
	return SectionInfo{}, false
}

func IsValidBackupID(id string) bool {
	if !validBackupIDRE.MatchString(id) {
		return false
	}
	return !strings.Contains(id, "..")
}

type FileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Manifest struct {
	FormatVersion   int            `json:"formatVersion"`
	ID              string         `json:"id"`
	Kind            string         `json:"kind"`
	CreatedAt       string         `json:"createdAt"`
	AppVersion      string         `json:"appVersion"`
	SchemaVersion   int            `json:"schemaVersion"`
	Portable        bool           `json:"portable"`
	SecretsExcluded bool           `json:"secretsExcluded"`
	StrippedSecrets []string       `json:"strippedSecrets,omitempty"`
	Note            string         `json:"note,omitempty"`
	Sections        []string       `json:"sections"`
	TableCounts     map[string]int `json:"tableCounts"`
	Files           []FileEntry    `json:"files"`
}

type BackupInfo struct {
	ID        string   `json:"id"`
	FileName  string   `json:"fileName"`
	SizeBytes int64    `json:"sizeBytes"`
	Manifest  Manifest `json:"manifest"`
}

type CreateRequest struct {
	Portable bool   `json:"portable"`
	Note     string `json:"note,omitempty"`
}

type RestoreRequest struct {
	BackupID string   `json:"backupId"`
	Sections []string `json:"sections,omitempty"`
}

type RestoreResult struct {
	RestoredSections []string       `json:"restoredSections"`
	SkippedSections  []string       `json:"skippedSections"`
	SafetyBackupID   string         `json:"safetyBackupId"`
	Portable         bool           `json:"portable"`
	SecretsExcluded  bool           `json:"secretsExcluded"`
	ReauthRequired   []string       `json:"reauthRequired"`
	TableCounts      map[string]int `json:"tableCounts"`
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
