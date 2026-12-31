package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

type Migration struct {
	Version int
	SQL     string
}

var baseMigrations = []Migration{
	{
		Version: 1,
		SQL:     `CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
	},
	{
		Version: 2,
		SQL: `CREATE TABLE IF NOT EXISTS chat_messages (
			seq         INTEGER PRIMARY KEY AUTOINCREMENT,
			id          TEXT NOT NULL UNIQUE,
			source      TEXT NOT NULL,
			author      TEXT NOT NULL,
			login       TEXT NOT NULL DEFAULT '',
			color       TEXT NOT NULL DEFAULT '',
			badges_json TEXT NOT NULL DEFAULT '[]',
			text        TEXT NOT NULL,
			emotes_json TEXT NOT NULL DEFAULT '[]',
			reply_json  TEXT NOT NULL DEFAULT '',
			timestamp   TEXT NOT NULL,
			kind        TEXT NOT NULL,
			deleted     INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX IF NOT EXISTS idx_chat_messages_timestamp ON chat_messages (timestamp DESC, seq DESC);
		CREATE INDEX IF NOT EXISTS idx_chat_messages_login ON chat_messages (login);`,
	},
	{
		Version: 3,
		SQL: `CREATE TABLE IF NOT EXISTS chat_screens (
			id                  TEXT PRIMARY KEY,
			name                TEXT NOT NULL,
			theme               TEXT NOT NULL DEFAULT 'classic',
			font_size           INTEGER NOT NULL DEFAULT 20,
			line_height         REAL NOT NULL DEFAULT 1.4,
			max_messages        INTEGER NOT NULL DEFAULT 20,
			fade_seconds        INTEGER NOT NULL DEFAULT 0,
			highlight_roles     INTEGER NOT NULL DEFAULT 1,
			show_badges         INTEGER NOT NULL DEFAULT 1,
			show_timestamps     INTEGER NOT NULL DEFAULT 0,
			show_channel_events INTEGER NOT NULL DEFAULT 1,
			hide_bots           INTEGER NOT NULL DEFAULT 1,
			created_at          TEXT NOT NULL,
			updated_at          TEXT NOT NULL
		);`,
	},
	{
		Version: 4,
		SQL: `ALTER TABLE chat_screens ADD COLUMN show_twitch_emotes INTEGER NOT NULL DEFAULT 1;
		ALTER TABLE chat_screens ADD COLUMN show_7tv_emotes    INTEGER NOT NULL DEFAULT 1;
		ALTER TABLE chat_screens ADD COLUMN show_bttv_emotes   INTEGER NOT NULL DEFAULT 1;
		ALTER TABLE chat_screens ADD COLUMN show_ffz_emotes    INTEGER NOT NULL DEFAULT 1;
		ALTER TABLE chat_screens ADD COLUMN emote_scale        REAL NOT NULL DEFAULT 1.0;`,
	},
	{
		Version: 5,
		SQL: `CREATE TABLE IF NOT EXISTS bot_commands (
			id              TEXT PRIMARY KEY,
			trigger         TEXT NOT NULL UNIQUE,
			response        TEXT NOT NULL,
			group_name      TEXT NOT NULL DEFAULT '',
			permission      TEXT NOT NULL DEFAULT 'everyone',
			cooldown_global INTEGER NOT NULL DEFAULT 5,
			cooldown_user   INTEGER NOT NULL DEFAULT 15,
			enabled         INTEGER NOT NULL DEFAULT 1,
			usage_count     INTEGER NOT NULL DEFAULT 0,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_bot_commands_group ON bot_commands (group_name);

		CREATE TABLE IF NOT EXISTS bot_timers (
			id               TEXT PRIMARY KEY,
			name             TEXT NOT NULL,
			message          TEXT NOT NULL,
			interval_seconds INTEGER NOT NULL DEFAULT 900,
			min_chat_lines   INTEGER NOT NULL DEFAULT 5,
			only_when_live   INTEGER NOT NULL DEFAULT 1,
			enabled          INTEGER NOT NULL DEFAULT 1,
			created_at       TEXT NOT NULL,
			updated_at       TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS bot_event_replies (
			event_type       TEXT PRIMARY KEY,
			template         TEXT NOT NULL,
			enabled          INTEGER NOT NULL DEFAULT 0,
			updated_at       TEXT NOT NULL
		);`,
	},
	{
		Version: 6,
		SQL: `CREATE TABLE IF NOT EXISTS tts_settings (
			id                 INTEGER PRIMARY KEY CHECK (id = 1),
			enabled            INTEGER NOT NULL DEFAULT 1,
			paused             INTEGER NOT NULL DEFAULT 0,
			engine             TEXT NOT NULL DEFAULT 'piper',
			trigger_mode       TEXT NOT NULL DEFAULT 'prefix',
			trigger_prefix     TEXT NOT NULL DEFAULT '!tts',
			reward_title       TEXT NOT NULL DEFAULT '',
			reward_id          TEXT NOT NULL DEFAULT '',
			allowed_roles_json TEXT NOT NULL DEFAULT '["everyone"]',
			min_length         INTEGER NOT NULL DEFAULT 2,
			max_length         INTEGER NOT NULL DEFAULT 240,
			strip_emotes       INTEGER NOT NULL DEFAULT 1,
			url_mode           TEXT NOT NULL DEFAULT 'replace',
			url_replacement    TEXT NOT NULL DEFAULT 'ссылка',
			cooldown_global    INTEGER NOT NULL DEFAULT 3,
			cooldown_user      INTEGER NOT NULL DEFAULT 15,
			volume             REAL NOT NULL DEFAULT 0.85,
			speech_rate        REAL NOT NULL DEFAULT 1.0,
			read_author        INTEGER NOT NULL DEFAULT 0,
			allow_demo         INTEGER NOT NULL DEFAULT 1,
			piper_voice        TEXT NOT NULL DEFAULT 'ru_RU-irina-medium',
			piper_bin_path     TEXT NOT NULL DEFAULT '',
			vosk_model_path    TEXT NOT NULL DEFAULT '',
			vosk_bin_path      TEXT NOT NULL DEFAULT '',
			yandex_voice       TEXT NOT NULL DEFAULT 'alena',
			yandex_folder_id   TEXT NOT NULL DEFAULT '',
			yandex_key_sealed  TEXT NOT NULL DEFAULT '',
			updated_at         TEXT NOT NULL DEFAULT ''
		);

		CREATE TABLE IF NOT EXISTS tts_bans (
			login      TEXT PRIMARY KEY,
			reason     TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		);`,
	},
	{
		Version: 7,
		SQL: `CREATE TABLE IF NOT EXISTS donation_providers (
			provider      TEXT PRIMARY KEY,
			enabled       INTEGER NOT NULL DEFAULT 0,
			config_json   TEXT NOT NULL DEFAULT '{}',
			secret_sealed TEXT NOT NULL DEFAULT '',
			last_cursor   TEXT NOT NULL DEFAULT '',
			updated_at    TEXT NOT NULL DEFAULT ''
		);

		CREATE TABLE IF NOT EXISTS donations (
			id             TEXT PRIMARY KEY,
			provider       TEXT NOT NULL,
			external_id    TEXT NOT NULL,
			donor_name     TEXT NOT NULL,
			amount         REAL NOT NULL DEFAULT 0,
			currency       TEXT NOT NULL DEFAULT 'RUB',
			amount_base    REAL NOT NULL DEFAULT 0,
			message        TEXT NOT NULL DEFAULT '',
			is_gift        INTEGER NOT NULL DEFAULT 0,
			gift_name      TEXT NOT NULL DEFAULT '',
			gift_image_url TEXT NOT NULL DEFAULT '',
			gift_price     REAL NOT NULL DEFAULT 0,
			is_test        INTEGER NOT NULL DEFAULT 0,
			excluded       INTEGER NOT NULL DEFAULT 0,
			created_at     TEXT NOT NULL,
			raw_json       TEXT NOT NULL DEFAULT '',
			UNIQUE(provider, external_id)
		);
		CREATE INDEX IF NOT EXISTS idx_donations_created_at ON donations (created_at DESC);
		CREATE INDEX IF NOT EXISTS idx_donations_provider ON donations (provider);

		CREATE TABLE IF NOT EXISTS channel_events (
			id           TEXT PRIMARY KEY,
			provider     TEXT NOT NULL,
			external_id  TEXT NOT NULL,
			event_type   TEXT NOT NULL,
			user_login   TEXT NOT NULL DEFAULT '',
			user_name    TEXT NOT NULL DEFAULT '',
			amount       TEXT NOT NULL DEFAULT '',
			currency     TEXT NOT NULL DEFAULT '',
			months       INTEGER NOT NULL DEFAULT 0,
			viewers      INTEGER NOT NULL DEFAULT 0,
			title        TEXT NOT NULL DEFAULT '',
			message      TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL DEFAULT '',
			is_test      INTEGER NOT NULL DEFAULT 0,
			created_at   TEXT NOT NULL,
			UNIQUE(provider, external_id)
		);
		CREATE INDEX IF NOT EXISTS idx_channel_events_created_at ON channel_events (created_at DESC);`,
	},
	{
		Version: 8,
		SQL: `CREATE TABLE IF NOT EXISTS alert_rules (
			id                  TEXT PRIMARY KEY,
			name                TEXT NOT NULL,
			event_type          TEXT NOT NULL,
			enabled             INTEGER NOT NULL DEFAULT 1,
			priority            INTEGER NOT NULL DEFAULT 0,
			min_amount          REAL NOT NULL DEFAULT 0,
			exact_amount        REAL NOT NULL DEFAULT 0,
			match_user          TEXT NOT NULL DEFAULT '',
			match_tier          TEXT NOT NULL DEFAULT '',
			duration_ms         INTEGER NOT NULL DEFAULT 6000,
			media_url           TEXT NOT NULL DEFAULT '',
			media_kind          TEXT NOT NULL DEFAULT '',
			media_size          INTEGER NOT NULL DEFAULT 280,
			sound_url           TEXT NOT NULL DEFAULT '',
			volume              REAL NOT NULL DEFAULT 0.8,
			text_template       TEXT NOT NULL DEFAULT '',
			font_family         TEXT NOT NULL DEFAULT 'Segoe UI',
			text_size           INTEGER NOT NULL DEFAULT 36,
			text_color          TEXT NOT NULL DEFAULT '#f2eff8',
			accent_color        TEXT NOT NULL DEFAULT '#abf2d0',
			bg_color            TEXT NOT NULL DEFAULT '#14131a',
			enter_anim          TEXT NOT NULL DEFAULT 'fade_up',
			exit_anim           TEXT NOT NULL DEFAULT 'fade_down',
			tts_engine          TEXT NOT NULL DEFAULT 'off',
			tts_min_amount      REAL NOT NULL DEFAULT 0,
			gift_hide_photo     INTEGER NOT NULL DEFAULT 0,
			gift_hide_price     INTEGER NOT NULL DEFAULT 0,
			gift_read_item_name INTEGER NOT NULL DEFAULT 1,
			created_at          TEXT NOT NULL,
			updated_at          TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_alert_rules_event_type ON alert_rules (event_type, enabled);`,
	},
	{
		Version: 9,
		SQL: `CREATE TABLE IF NOT EXISTS goal_settings (
			id                 INTEGER PRIMARY KEY CHECK (id = 1),
			title              TEXT NOT NULL DEFAULT 'Сбор на новый микрофон',
			target_amount      REAL NOT NULL DEFAULT 10000,
			start_offset       REAL NOT NULL DEFAULT 0,
			currency           TEXT NOT NULL DEFAULT 'RUB',
			currency_format    TEXT NOT NULL DEFAULT 'symbol',
			include_gifts      INTEGER NOT NULL DEFAULT 1,
			since_timestamp    TEXT NOT NULL DEFAULT '',
			source_mode        TEXT NOT NULL DEFAULT 'ledger',
			external_provider  TEXT NOT NULL DEFAULT '',
			external_url       TEXT NOT NULL DEFAULT '',
			theme              TEXT NOT NULL DEFAULT 'classic',
			bar_color          TEXT NOT NULL DEFAULT '#abf2d0',
			track_color        TEXT NOT NULL DEFAULT '#24222c',
			text_color         TEXT NOT NULL DEFAULT '#f2eff8',
			bg_color           TEXT NOT NULL DEFAULT '#14131a',
			show_percent       INTEGER NOT NULL DEFAULT 1,
			show_remaining     INTEGER NOT NULL DEFAULT 0,
			updated_at         TEXT NOT NULL DEFAULT ''
		);`,
	},
	{
		Version: 10,
		SQL: `CREATE TABLE IF NOT EXISTS donate_stat_widgets (
			id                    TEXT PRIMARY KEY,
			name                  TEXT NOT NULL,
			mode                  TEXT NOT NULL DEFAULT 'top_donors',
			window_kind           TEXT NOT NULL DEFAULT 'stream',
			preset                TEXT NOT NULL DEFAULT 'list',
			limit_count           INTEGER NOT NULL DEFAULT 5,
			title                 TEXT NOT NULL DEFAULT '',
			currency              TEXT NOT NULL DEFAULT 'RUB',
			currency_format       TEXT NOT NULL DEFAULT 'symbol',
			timezone              TEXT NOT NULL DEFAULT '',
			include_gifts         INTEGER NOT NULL DEFAULT 1,
			show_anonymous        INTEGER NOT NULL DEFAULT 1,
			anonymous_label       TEXT NOT NULL DEFAULT 'Аноним',
			show_messages         INTEGER NOT NULL DEFAULT 1,
			max_name_length       INTEGER NOT NULL DEFAULT 24,
			reveal_mode           TEXT NOT NULL DEFAULT 'simultaneous',
			carousel_blocks_json  TEXT NOT NULL DEFAULT '["top_donors","biggest","latest","period_total"]',
			carousel_interval_sec INTEGER NOT NULL DEFAULT 8,
			bg_color              TEXT NOT NULL DEFAULT '#14131a',
			card_color            TEXT NOT NULL DEFAULT '#1c1b24',
			text_color            TEXT NOT NULL DEFAULT '#f2eff8',
			accent_color          TEXT NOT NULL DEFAULT '#abf2d0',
			created_at            TEXT NOT NULL,
			updated_at            TEXT NOT NULL
		);`,
	},
	{
		Version: 11,
		SQL: `CREATE TABLE IF NOT EXISTS donor_aliases (
			alias_name     TEXT PRIMARY KEY,
			canonical_name TEXT NOT NULL,
			created_at     TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS donor_flags (
			donor_name TEXT PRIMARY KEY,
			hidden     INTEGER NOT NULL DEFAULT 1,
			note       TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS manual_streams (
			id         TEXT PRIMARY KEY,
			title      TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL,
			ended_at   TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX IF NOT EXISTS idx_manual_streams_started_at ON manual_streams (started_at DESC);`,
	},
	{
		Version: 12,
		SQL: `CREATE TABLE IF NOT EXISTS obs_profiles (
			id              TEXT PRIMARY KEY,
			name            TEXT NOT NULL,
			host            TEXT NOT NULL DEFAULT '127.0.0.1',
			port            INTEGER NOT NULL DEFAULT 4455,
			use_tls         INTEGER NOT NULL DEFAULT 0,
			password_sealed TEXT NOT NULL DEFAULT '',
			widget_base_url TEXT NOT NULL DEFAULT '',
			obs_config_dir  TEXT NOT NULL DEFAULT '',
			priority        INTEGER NOT NULL DEFAULT 0,
			enabled         INTEGER NOT NULL DEFAULT 1,
			auto_connect    INTEGER NOT NULL DEFAULT 1,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL
		);`,
	},
	{
		Version: 13,
		SQL: `CREATE TABLE IF NOT EXISTS counters (
			id                TEXT PRIMARY KEY,
			name              TEXT NOT NULL,
			kind              TEXT NOT NULL DEFAULT 'number',
			command           TEXT NOT NULL DEFAULT '',
			command_role      TEXT NOT NULL DEFAULT 'moderator',
			prefix            TEXT NOT NULL DEFAULT '',
			suffix            TEXT NOT NULL DEFAULT '',
			initial_value     REAL NOT NULL DEFAULT 0,
			current_value     REAL NOT NULL DEFAULT 0,
			step              REAL NOT NULL DEFAULT 1,
			min_value         REAL,
			max_value         REAL,
			timer_state       TEXT NOT NULL DEFAULT 'paused',
			timer_started_at  TEXT NOT NULL DEFAULT '',
			timer_target_at   TEXT NOT NULL DEFAULT '',
			remaining_seconds REAL NOT NULL DEFAULT 0,
			elapsed_seconds   REAL NOT NULL DEFAULT 0,
			only_when_live    INTEGER NOT NULL DEFAULT 0,
			zero_fired        INTEGER NOT NULL DEFAULT 0,
			zero_sound        TEXT NOT NULL DEFAULT 'chime',
			zero_text         TEXT NOT NULL DEFAULT '',
			zero_chat_message TEXT NOT NULL DEFAULT '',
			zero_obs_scene    TEXT NOT NULL DEFAULT '',
			theme             TEXT NOT NULL DEFAULT 'badge',
			accent_color      TEXT NOT NULL DEFAULT '#abf2d0',
			text_color        TEXT NOT NULL DEFAULT '#f2eff8',
			bg_color          TEXT NOT NULL DEFAULT '#14131a',
			created_at        TEXT NOT NULL,
			updated_at        TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS counter_bindings (
			id           TEXT PRIMARY KEY,
			counter_id   TEXT NOT NULL,
			event_type   TEXT NOT NULL,
			mode         TEXT NOT NULL DEFAULT 'per_event',
			delta        REAL NOT NULL DEFAULT 1,
			unit_size    REAL NOT NULL DEFAULT 1,
			remainder    REAL NOT NULL DEFAULT 0,
			min_amount   REAL,
			max_amount   REAL,
			keyword      TEXT NOT NULL DEFAULT '',
			reward_match TEXT NOT NULL DEFAULT '',
			enabled      INTEGER NOT NULL DEFAULT 1,
			created_at   TEXT NOT NULL,
			updated_at   TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_counter_bindings_counter ON counter_bindings (counter_id);

		CREATE TABLE IF NOT EXISTS counter_log (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			counter_id TEXT NOT NULL,
			action     TEXT NOT NULL,
			delta      REAL NOT NULL DEFAULT 0,
			old_value  REAL NOT NULL DEFAULT 0,
			new_value  REAL NOT NULL DEFAULT 0,
			actor      TEXT NOT NULL DEFAULT '',
			source     TEXT NOT NULL DEFAULT '',
			note       TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_counter_log_counter_created ON counter_log (counter_id, id DESC);`,
	},
	{
		Version: 14,
		SQL: `CREATE TABLE IF NOT EXISTS special_overlay_settings (
			key         TEXT PRIMARY KEY,
			config_json TEXT NOT NULL,
			updated_at  TEXT NOT NULL
		);`,
	},
	{
		Version: 15,
		SQL: `CREATE TABLE IF NOT EXISTS credits_settings (
			id          INTEGER PRIMARY KEY CHECK (id = 1),
			config_json TEXT NOT NULL,
			updated_at  TEXT NOT NULL
		);`,
	},
	{
		Version: 16,
		SQL: `CREATE TABLE IF NOT EXISTS polls_settings (
			id          INTEGER PRIMARY KEY CHECK (id = 1),
			config_json TEXT NOT NULL,
			updated_at  TEXT NOT NULL
		);`,
	},
	{
		Version: 17,
		SQL: `CREATE TABLE IF NOT EXISTS quotes (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			text       TEXT NOT NULL,
			author     TEXT NOT NULL DEFAULT '',
			submitter  TEXT NOT NULL DEFAULT '',
			game       TEXT NOT NULL DEFAULT '',
			status     TEXT NOT NULL DEFAULT 'pending',
			play_count INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_quotes_status_id ON quotes (status, id DESC);

		CREATE TABLE IF NOT EXISTS media_items (
			id            TEXT PRIMARY KEY,
			name          TEXT NOT NULL,
			action_kind   TEXT NOT NULL DEFAULT 'media',
			media_url     TEXT NOT NULL DEFAULT '',
			media_kind    TEXT NOT NULL DEFAULT '',
			sound_url     TEXT NOT NULL DEFAULT '',
			text_template TEXT NOT NULL DEFAULT '',
			preset        TEXT NOT NULL DEFAULT 'classic',
			duration_ms   INTEGER NOT NULL DEFAULT 6000,
			volume        REAL NOT NULL DEFAULT 0.85,
			reward_id     TEXT NOT NULL DEFAULT '',
			reward_title  TEXT NOT NULL DEFAULT '',
			enabled       INTEGER NOT NULL DEFAULT 1,
			play_count    INTEGER NOT NULL DEFAULT 0,
			created_at    TEXT NOT NULL,
			updated_at    TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_media_items_reward ON media_items (reward_id, enabled);

		CREATE TABLE IF NOT EXISTS media_queue (
			id          INTEGER PRIMARY KEY AUTOINCREMENT,
			item_type   TEXT NOT NULL,
			ref_id      TEXT NOT NULL DEFAULT '',
			title       TEXT NOT NULL DEFAULT '',
			body        TEXT NOT NULL DEFAULT '',
			author      TEXT NOT NULL DEFAULT '',
			submitter   TEXT NOT NULL DEFAULT '',
			media_url   TEXT NOT NULL DEFAULT '',
			media_kind  TEXT NOT NULL DEFAULT '',
			sound_url   TEXT NOT NULL DEFAULT '',
			preset      TEXT NOT NULL DEFAULT 'classic',
			duration_ms INTEGER NOT NULL DEFAULT 6000,
			volume      REAL NOT NULL DEFAULT 0.85,
			status      TEXT NOT NULL DEFAULT 'queued',
			free_replay INTEGER NOT NULL DEFAULT 0,
			created_at  TEXT NOT NULL,
			played_at   TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX IF NOT EXISTS idx_media_queue_status_id ON media_queue (status, id ASC);`,
	},
	{
		Version: 18,
		SQL: `CREATE TABLE IF NOT EXISTS achievements (
			id              TEXT PRIMARY KEY,
			title           TEXT NOT NULL,
			description     TEXT NOT NULL DEFAULT '',
			icon            TEXT NOT NULL DEFAULT '🏆',
			condition_type  TEXT NOT NULL,
			threshold       REAL NOT NULL DEFAULT 1,
			keyword         TEXT NOT NULL DEFAULT '',
			tier            TEXT NOT NULL DEFAULT 'bronze',
			secret          INTEGER NOT NULL DEFAULT 0,
			bonus_reward    TEXT NOT NULL DEFAULT '',
			enabled         INTEGER NOT NULL DEFAULT 1,
			built_in        INTEGER NOT NULL DEFAULT 0,
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS viewer_achievements (
			achievement_id TEXT NOT NULL,
			viewer_login   TEXT NOT NULL,
			viewer_name    TEXT NOT NULL DEFAULT '',
			progress       REAL NOT NULL DEFAULT 0,
			unlocked_at    TEXT NOT NULL,
			PRIMARY KEY (achievement_id, viewer_login)
		);
		CREATE INDEX IF NOT EXISTS idx_viewer_achievements_viewer ON viewer_achievements (viewer_login);
		CREATE INDEX IF NOT EXISTS idx_viewer_achievements_unlocked ON viewer_achievements (unlocked_at DESC);`,
	},
}

func Open(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := Migrate(context.Background(), db, baseMigrations); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// Migrate applies sequential schema migrations atomically and records PRAGMA user_version.
func Migrate(ctx context.Context, db *sql.DB, migrations []Migration) error {
	if len(migrations) == 0 {
		return errors.New("migrations must not be empty")
	}
	for i, m := range migrations {
		want := i + 1
		if m.Version != want {
			return fmt.Errorf("migration version %d at index %d, want %d", m.Version, i, want)
		}
		if strings.TrimSpace(m.SQL) == "" {
			return fmt.Errorf("migration %d SQL must not be empty", m.Version)
		}
	}
	var current int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&current); err != nil {
		return err
	}
	if current > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than supported version %d", current, len(migrations))
	}
	for _, m := range migrations {
		if m.Version <= current {
			continue
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply migration %d: %w", m.Version, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", m.Version)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.Version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.Version, err)
		}
	}
	return nil
}

func Get(ctx context.Context, db *sql.DB, key string) (string, error) {
	var value string
	err := db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	return value, err
}

func Set(ctx context.Context, db *sql.DB, key, value string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
