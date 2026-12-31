package media

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/storage"
)

const settingsKVKey = "media.settings"

type Store struct {
	db *sql.DB
}

func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func randItemID() string {
	var rb [4]byte
	_, _ = rand.Read(rb[:])
	return "med-" + hex.EncodeToString(rb[:])
}

func (s *Store) GetSettings(ctx context.Context) (Settings, error) {
	if s.db == nil {
		return DefaultSettings(), nil
	}
	raw, err := storage.Get(ctx, s.db, settingsKVKey)
	if errors.Is(err, sql.ErrNoRows) || raw == "" {
		return DefaultSettings(), nil
	}
	if err != nil {
		return Settings{}, err
	}
	cfg := DefaultSettings()
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return DefaultSettings(), nil
	}
	return NormalizeSettings(cfg), nil
}

func (s *Store) SaveSettings(ctx context.Context, cfg Settings) error {
	if s.db == nil {
		return nil
	}
	raw, err := json.Marshal(NormalizeSettings(cfg))
	if err != nil {
		return err
	}
	return storage.Set(ctx, s.db, settingsKVKey, string(raw))
}

func (s *Store) ListQuotes(ctx context.Context, query, status string) ([]Quote, error) {
	var (
		clauses []string
		args    []any
	)
	st := strings.ToLower(strings.TrimSpace(status))
	if validQuoteStatuses[st] {
		clauses = append(clauses, `status = ?`)
		args = append(args, st)
	}
	q := strings.TrimSpace(query)
	if q != "" {
		like := "%" + q + "%"
		clauses = append(clauses, `(text LIKE ? OR author LIKE ? OR submitter LIKE ? OR game LIKE ?)`)
		args = append(args, like, like, like, like)
	}
	sqlText := `SELECT id, text, author, submitter, game, status, play_count, created_at, updated_at FROM quotes`
	if len(clauses) > 0 {
		sqlText += ` WHERE ` + strings.Join(clauses, ` AND `)
	}
	sqlText += ` ORDER BY id DESC LIMIT 500`
	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Quote{}
	for rows.Next() {
		var qt Quote
		if err := rows.Scan(&qt.ID, &qt.Text, &qt.Author, &qt.Submitter, &qt.Game, &qt.Status, &qt.PlayCount, &qt.CreatedAt, &qt.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, qt)
	}
	return out, rows.Err()
}

func (s *Store) GetQuote(ctx context.Context, id int64) (Quote, error) {
	var qt Quote
	err := s.db.QueryRowContext(ctx, `SELECT id, text, author, submitter, game, status, play_count, created_at, updated_at FROM quotes WHERE id = ?`, id).
		Scan(&qt.ID, &qt.Text, &qt.Author, &qt.Submitter, &qt.Game, &qt.Status, &qt.PlayCount, &qt.CreatedAt, &qt.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Quote{}, ErrNotFound
	}
	return qt, err
}

func (s *Store) CreateQuote(ctx context.Context, in Quote, now time.Time) (Quote, error) {
	text := clampRunes(in.Text, maxQuoteTextRunes)
	if text == "" || hasControlChar(text) {
		return Quote{}, ErrInvalidInput
	}
	author := clampRunes(in.Author, maxAuthorRunes)
	submitter := clampRunes(in.Submitter, maxSubmitterRunes)
	game := clampRunes(in.Game, maxGameRunes)
	if hasControlChar(author) || hasControlChar(submitter) || hasControlChar(game) {
		return Quote{}, ErrInvalidInput
	}
	st := strings.ToLower(strings.TrimSpace(in.Status))
	if !validQuoteStatuses[st] {
		st = QuotePending
	}
	ts := now.UTC().Format(time.RFC3339)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO quotes (text, author, submitter, game, status, play_count, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 0, ?, ?)
	`, text, author, submitter, game, st, ts, ts)
	if err != nil {
		return Quote{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Quote{}, err
	}
	return Quote{
		ID:        id,
		Text:      text,
		Author:    author,
		Submitter: submitter,
		Game:      game,
		Status:    st,
		CreatedAt: ts,
		UpdatedAt: ts,
	}, nil
}

func (s *Store) UpdateQuote(ctx context.Context, id int64, in Quote, now time.Time) (Quote, error) {
	cur, err := s.GetQuote(ctx, id)
	if err != nil {
		return Quote{}, err
	}
	if strings.TrimSpace(in.Text) != "" {
		t := clampRunes(in.Text, maxQuoteTextRunes)
		if hasControlChar(t) {
			return Quote{}, ErrInvalidInput
		}
		cur.Text = t
	}
	if in.Author != "" || strings.TrimSpace(in.Text) != "" {
		a := clampRunes(in.Author, maxAuthorRunes)
		if hasControlChar(a) {
			return Quote{}, ErrInvalidInput
		}
		cur.Author = a
	}
	if in.Game != "" || strings.TrimSpace(in.Text) != "" {
		g := clampRunes(in.Game, maxGameRunes)
		if hasControlChar(g) {
			return Quote{}, ErrInvalidInput
		}
		cur.Game = g
	}
	st := strings.ToLower(strings.TrimSpace(in.Status))
	if st != "" {
		if !validQuoteStatuses[st] {
			return Quote{}, ErrInvalidInput
		}
		cur.Status = st
	}
	cur.UpdatedAt = now.UTC().Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx, `UPDATE quotes SET text = ?, author = ?, game = ?, status = ?, updated_at = ? WHERE id = ?`,
		cur.Text, cur.Author, cur.Game, cur.Status, cur.UpdatedAt, id); err != nil {
		return Quote{}, err
	}
	return cur, nil
}

func (s *Store) DeleteQuote(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM quotes WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) RandomApprovedQuote(ctx context.Context) (Quote, error) {
	var qt Quote
	err := s.db.QueryRowContext(ctx, `SELECT id, text, author, submitter, game, status, play_count, created_at, updated_at FROM quotes WHERE status = 'approved' ORDER BY RANDOM() LIMIT 1`).
		Scan(&qt.ID, &qt.Text, &qt.Author, &qt.Submitter, &qt.Game, &qt.Status, &qt.PlayCount, &qt.CreatedAt, &qt.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Quote{}, ErrNotFound
	}
	return qt, err
}

func (s *Store) IncrementQuotePlay(ctx context.Context, id int64) {
	_, _ = s.db.ExecContext(ctx, `UPDATE quotes SET play_count = play_count + 1 WHERE id = ?`, id)
}

func (s *Store) CountPendingQuotes(ctx context.Context) int {
	var n int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM quotes WHERE status = 'pending'`).Scan(&n)
	return n
}

func scanItem(scan func(dest ...any) error) (MediaItem, error) {
	var (
		it      MediaItem
		enabled int
	)
	if err := scan(&it.ID, &it.Name, &it.ActionKind, &it.MediaURL, &it.MediaKind, &it.SoundURL, &it.TextTemplate, &it.Preset, &it.DurationMs, &it.Volume, &it.RewardID, &it.RewardTitle, &enabled, &it.PlayCount, &it.CreatedAt, &it.UpdatedAt); err != nil {
		return MediaItem{}, err
	}
	it.Enabled = enabled != 0
	return it, nil
}

func normalizeMediaItem(in MediaItem) (MediaItem, error) {
	out := in
	out.Name = clampRunes(out.Name, maxNameRunes)
	if out.Name == "" || hasControlChar(out.Name) {
		return MediaItem{}, ErrInvalidInput
	}
	out.ActionKind = strings.ToLower(strings.TrimSpace(out.ActionKind))
	if out.ActionKind == "" {
		out.ActionKind = ActionMedia
	}
	if !validActions[out.ActionKind] {
		return MediaItem{}, ErrInvalidInput
	}
	out.MediaURL, out.MediaKind = normalizeAssetURL(out.MediaURL, false)
	out.SoundURL, _ = normalizeAssetURL(out.SoundURL, true)
	out.TextTemplate = clampRunes(out.TextTemplate, maxTemplateRunes)
	if hasControlChar(out.TextTemplate) {
		return MediaItem{}, ErrInvalidInput
	}
	out.Preset = NormalizePreset(out.Preset)
	if out.DurationMs <= 0 {
		out.DurationMs = DefaultDurationMs
	} else if out.DurationMs < MinDurationMs {
		out.DurationMs = MinDurationMs
	} else if out.DurationMs > MaxDurationMs {
		out.DurationMs = MaxDurationMs
	}
	if out.Volume < 0 {
		out.Volume = 0
	} else if out.Volume > 1 {
		out.Volume = 1
	}
	out.RewardID = clampRunes(out.RewardID, maxRewardRunes)
	out.RewardTitle = clampRunes(out.RewardTitle, maxRewardRunes)
	return out, nil
}

func (s *Store) ListItems(ctx context.Context) ([]MediaItem, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, action_kind, media_url, media_kind, sound_url, text_template, preset, duration_ms, volume, reward_id, reward_title, enabled, play_count, created_at, updated_at FROM media_items ORDER BY created_at DESC, name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MediaItem{}
	for rows.Next() {
		it, err := scanItem(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) GetItem(ctx context.Context, id string) (MediaItem, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, name, action_kind, media_url, media_kind, sound_url, text_template, preset, duration_ms, volume, reward_id, reward_title, enabled, play_count, created_at, updated_at FROM media_items WHERE id = ?`, id)
	it, err := scanItem(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return MediaItem{}, ErrNotFound
	}
	return it, err
}

func (s *Store) CreateItem(ctx context.Context, in MediaItem, now time.Time) (MediaItem, error) {
	norm, err := normalizeMediaItem(in)
	if err != nil {
		return MediaItem{}, err
	}
	norm.ID = randItemID()
	ts := now.UTC().Format(time.RFC3339)
	norm.CreatedAt = ts
	norm.UpdatedAt = ts
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO media_items (id, name, action_kind, media_url, media_kind, sound_url, text_template, preset, duration_ms, volume, reward_id, reward_title, enabled, play_count, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)
	`, norm.ID, norm.Name, norm.ActionKind, norm.MediaURL, norm.MediaKind, norm.SoundURL, norm.TextTemplate, norm.Preset, norm.DurationMs, norm.Volume, norm.RewardID, norm.RewardTitle, boolInt(norm.Enabled), norm.CreatedAt, norm.UpdatedAt); err != nil {
		return MediaItem{}, err
	}
	return norm, nil
}

func (s *Store) UpdateItem(ctx context.Context, id string, in MediaItem, now time.Time) (MediaItem, error) {
	cur, err := s.GetItem(ctx, id)
	if err != nil {
		return MediaItem{}, err
	}
	norm, err := normalizeMediaItem(in)
	if err != nil {
		return MediaItem{}, err
	}
	norm.ID = cur.ID
	norm.PlayCount = cur.PlayCount
	norm.CreatedAt = cur.CreatedAt
	norm.UpdatedAt = now.UTC().Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx, `
		UPDATE media_items SET name = ?, action_kind = ?, media_url = ?, media_kind = ?, sound_url = ?, text_template = ?, preset = ?, duration_ms = ?, volume = ?, reward_id = ?, reward_title = ?, enabled = ?, updated_at = ? WHERE id = ?
	`, norm.Name, norm.ActionKind, norm.MediaURL, norm.MediaKind, norm.SoundURL, norm.TextTemplate, norm.Preset, norm.DurationMs, norm.Volume, norm.RewardID, norm.RewardTitle, boolInt(norm.Enabled), norm.UpdatedAt, id); err != nil {
		return MediaItem{}, err
	}
	return norm, nil
}

func (s *Store) DeleteItem(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM media_items WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) IncrementItemPlay(ctx context.Context, id string) {
	_, _ = s.db.ExecContext(ctx, `UPDATE media_items SET play_count = play_count + 1 WHERE id = ?`, id)
}

func scanQueueEntry(scan func(dest ...any) error) (QueueEntry, error) {
	var (
		e          QueueEntry
		freeReplay int
	)
	if err := scan(&e.ID, &e.ItemType, &e.RefID, &e.Title, &e.Body, &e.Author, &e.Submitter, &e.MediaURL, &e.MediaKind, &e.SoundURL, &e.Preset, &e.DurationMs, &e.Volume, &e.Status, &freeReplay, &e.CreatedAt, &e.PlayedAt); err != nil {
		return QueueEntry{}, err
	}
	e.FreeReplay = freeReplay != 0
	return e, nil
}

func (s *Store) InsertQueueEntry(ctx context.Context, e QueueEntry) (QueueEntry, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO media_queue (item_type, ref_id, title, body, author, submitter, media_url, media_kind, sound_url, preset, duration_ms, volume, status, free_replay, created_at, played_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, e.ItemType, e.RefID, e.Title, e.Body, e.Author, e.Submitter, e.MediaURL, e.MediaKind, e.SoundURL, e.Preset, e.DurationMs, e.Volume, e.Status, boolInt(e.FreeReplay), e.CreatedAt, e.PlayedAt)
	if err != nil {
		return QueueEntry{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return QueueEntry{}, err
	}
	e.ID = id
	return e, nil
}

func (s *Store) UpdateQueueStatus(ctx context.Context, id int64, status, playedAt string) {
	_, _ = s.db.ExecContext(ctx, `UPDATE media_queue SET status = ?, played_at = ? WHERE id = ?`, status, playedAt, id)
}

func (s *Store) MarkStalePlayingDone(ctx context.Context) {
	if s.db == nil {
		return
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE media_queue SET status = 'completed' WHERE status = 'playing'`)
}

func (s *Store) ListQueueByStatus(ctx context.Context, status string, limit int) ([]QueueEntry, error) {
	order := `ASC`
	if status == QueueCompleted || status == QueueSkipped {
		order = `DESC`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, item_type, ref_id, title, body, author, submitter, media_url, media_kind, sound_url, preset, duration_ms, volume, status, free_replay, created_at, played_at FROM media_queue WHERE status = ? ORDER BY id `+order+` LIMIT ?`, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QueueEntry{}
	for rows.Next() {
		e, err := scanQueueEntry(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) ListRecentPlayed(ctx context.Context, limit int) ([]QueueEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, item_type, ref_id, title, body, author, submitter, media_url, media_kind, sound_url, preset, duration_ms, volume, status, free_replay, created_at, played_at FROM media_queue WHERE status IN ('completed', 'skipped') ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QueueEntry{}
	for rows.Next() {
		e, err := scanQueueEntry(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) GetQueueEntry(ctx context.Context, id int64) (QueueEntry, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, item_type, ref_id, title, body, author, submitter, media_url, media_kind, sound_url, preset, duration_ms, volume, status, free_replay, created_at, played_at FROM media_queue WHERE id = ?`, id)
	e, err := scanQueueEntry(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return QueueEntry{}, ErrNotFound
	}
	return e, err
}

func (s *Store) ClearQueued(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM media_queue WHERE status = 'queued'`)
	return err
}

func (s *Store) TrimQueueHistory(ctx context.Context, keep int) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM media_queue WHERE status IN ('completed', 'skipped') AND id NOT IN (SELECT id FROM media_queue WHERE status IN ('completed', 'skipped') ORDER BY id DESC LIMIT ?)`, keep)
}
