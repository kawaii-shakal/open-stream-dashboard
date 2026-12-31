package achievements

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/storage"
)

const settingsKVKey = "achievements.settings"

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

func randAchID() string {
	var rb [4]byte
	_, _ = rand.Read(rb[:])
	return "ach-" + hex.EncodeToString(rb[:])
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func rarityPct(holders, active int) float64 {
	if active <= 0 || holders <= 0 {
		return 0
	}
	pct := float64(holders) * 100 / float64(active)
	if pct > 100 {
		pct = 100
	}
	return round1(pct)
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

func (s *Store) SeedBuiltIns(ctx context.Context, now time.Time) error {
	if s.db == nil {
		return nil
	}
	ts := now.UTC().Format(time.RFC3339)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, `
		INSERT OR IGNORE INTO achievements
			(id, title, description, icon, condition_type, threshold, keyword, tier, secret, bonus_reward, enabled, built_in, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, a := range BuiltInCatalog() {
		if _, err := stmt.ExecContext(ctx, a.ID, a.Title, a.Description, a.Icon, a.ConditionType, a.Threshold, a.Keyword, a.Tier, boolInt(a.Secret), a.BonusReward, boolInt(a.Enabled), ts, ts); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func scanAchievement(scan func(dest ...any) error) (Achievement, error) {
	var (
		a              Achievement
		secret, en, bi int
	)
	if err := scan(&a.ID, &a.Title, &a.Description, &a.Icon, &a.ConditionType, &a.Threshold, &a.Keyword, &a.Tier, &secret, &a.BonusReward, &en, &bi, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return Achievement{}, err
	}
	a.Secret = secret != 0
	a.Enabled = en != 0
	a.BuiltIn = bi != 0
	return a, nil
}

func (s *Store) loadUnlockCounts(ctx context.Context, bots BotChecker) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT achievement_id, viewer_login FROM viewer_achievements`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int)
	for rows.Next() {
		var achID, login string
		if err := rows.Scan(&achID, &login); err != nil {
			return nil, err
		}
		if isExcludedLogin(login, bots) {
			continue
		}
		counts[achID]++
	}
	return counts, rows.Err()
}

func (s *Store) ListAchievements(ctx context.Context, bots BotChecker, activeViewers int) ([]Achievement, error) {
	counts, err := s.loadUnlockCounts(ctx, bots)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, title, description, icon, condition_type, threshold, keyword, tier, secret, bonus_reward, enabled, built_in, created_at, updated_at
		FROM achievements
		ORDER BY built_in DESC, tier ASC, threshold ASC, title ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Achievement{}
	for rows.Next() {
		a, err := scanAchievement(rows.Scan)
		if err != nil {
			return nil, err
		}
		a.UnlockedCount = counts[a.ID]
		a.RarityPercent = rarityPct(a.UnlockedCount, activeViewers)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetAchievement(ctx context.Context, id string) (Achievement, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, title, description, icon, condition_type, threshold, keyword, tier, secret, bonus_reward, enabled, built_in, created_at, updated_at
		FROM achievements WHERE id = ?
	`, id)
	a, err := scanAchievement(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Achievement{}, ErrNotFound
	}
	return a, err
}

func (s *Store) CreateAchievement(ctx context.Context, in Achievement, now time.Time) (Achievement, error) {
	norm, err := NormalizeAchievement(in)
	if err != nil {
		return Achievement{}, err
	}
	norm.ID = randAchID()
	norm.BuiltIn = false
	ts := now.UTC().Format(time.RFC3339)
	norm.CreatedAt = ts
	norm.UpdatedAt = ts
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO achievements
			(id, title, description, icon, condition_type, threshold, keyword, tier, secret, bonus_reward, enabled, built_in, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)
	`, norm.ID, norm.Title, norm.Description, norm.Icon, norm.ConditionType, norm.Threshold, norm.Keyword, norm.Tier, boolInt(norm.Secret), norm.BonusReward, boolInt(norm.Enabled), ts, ts); err != nil {
		return Achievement{}, err
	}
	return norm, nil
}

func (s *Store) UpdateAchievement(ctx context.Context, id string, in Achievement, now time.Time) (Achievement, error) {
	cur, err := s.GetAchievement(ctx, id)
	if err != nil {
		return Achievement{}, err
	}
	norm, err := NormalizeAchievement(in)
	if err != nil {
		return Achievement{}, err
	}
	norm.ID = cur.ID
	norm.BuiltIn = cur.BuiltIn
	norm.CreatedAt = cur.CreatedAt
	norm.UpdatedAt = now.UTC().Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx, `
		UPDATE achievements
		SET title = ?, description = ?, icon = ?, condition_type = ?, threshold = ?, keyword = ?, tier = ?, secret = ?, bonus_reward = ?, enabled = ?, updated_at = ?
		WHERE id = ?
	`, norm.Title, norm.Description, norm.Icon, norm.ConditionType, norm.Threshold, norm.Keyword, norm.Tier, boolInt(norm.Secret), norm.BonusReward, boolInt(norm.Enabled), norm.UpdatedAt, id); err != nil {
		return Achievement{}, err
	}
	return norm, nil
}

func (s *Store) DeleteAchievement(ctx context.Context, id string) error {
	cur, err := s.GetAchievement(ctx, id)
	if err != nil {
		return err
	}
	if cur.BuiltIn {
		return ErrBuiltInProtected
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM viewer_achievements WHERE achievement_id = ?`, id); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM achievements WHERE id = ?`, id)
	return err
}

func (s *Store) GrantUnlock(ctx context.Context, achID, login, name string, progress float64, unlockedAt time.Time) (bool, error) {
	nl := normalizeLogin(login)
	if nl == "" {
		return false, nil
	}
	disp := strings.TrimSpace(name)
	if disp == "" {
		disp = nl
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO viewer_achievements (achievement_id, viewer_login, viewer_name, progress, unlocked_at)
		VALUES (?, ?, ?, ?, ?)
	`, achID, nl, disp, progress, unlockedAt.UTC().Format(time.RFC3339))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) PurgeBotUnlocks(ctx context.Context, bots BotChecker) (int, error) {
	if bots == nil {
		return 0, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT viewer_login FROM viewer_achievements`)
	if err != nil {
		return 0, err
	}
	var toDelete []string
	for rows.Next() {
		var login string
		if err := rows.Scan(&login); err != nil {
			_ = rows.Close()
			return 0, err
		}
		if bots.IsBot(login) {
			toDelete = append(toDelete, login)
		}
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	purged := 0
	for _, login := range toDelete {
		res, err := s.db.ExecContext(ctx, `DELETE FROM viewer_achievements WHERE viewer_login = ?`, login)
		if err != nil {
			return purged, err
		}
		n, _ := res.RowsAffected()
		purged += int(n)
	}
	return purged, nil
}

func (s *Store) CountActiveViewers(ctx context.Context, bots BotChecker) int {
	seen := make(map[string]struct{})
	addQuery := func(q string) {
		rows, err := s.db.QueryContext(ctx, q)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				continue
			}
			login := normalizeLogin(raw)
			if !isExcludedLogin(login, bots) {
				seen[login] = struct{}{}
			}
		}
	}
	addQuery(`SELECT DISTINCT CASE WHEN login != '' THEN login ELSE author END FROM chat_messages WHERE deleted = 0`)
	addQuery(`SELECT DISTINCT donor_name FROM donations WHERE is_test = 0 AND excluded = 0`)
	addQuery(`SELECT DISTINCT CASE WHEN user_login != '' THEN user_login ELSE user_name END FROM channel_events WHERE is_test = 0`)
	addQuery(`SELECT DISTINCT viewer_login FROM viewer_achievements`)
	return len(seen)
}

func (s *Store) ListRecentUnlocks(ctx context.Context, limit int, bots BotChecker, activeViewers int) ([]ViewerUnlock, error) {
	counts, err := s.loadUnlockCounts(ctx, bots)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT va.achievement_id, a.title, a.description, a.icon, a.tier, a.secret,
		       va.viewer_login, va.viewer_name, va.progress, va.unlocked_at
		FROM viewer_achievements va
		JOIN achievements a ON a.id = va.achievement_id
		ORDER BY va.unlocked_at DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ViewerUnlock{}
	for rows.Next() {
		var (
			u      ViewerUnlock
			secret int
		)
		if err := rows.Scan(&u.AchievementID, &u.Title, &u.Description, &u.Icon, &u.Tier, &secret, &u.ViewerLogin, &u.ViewerName, &u.Progress, &u.UnlockedAt); err != nil {
			return nil, err
		}
		if isExcludedLogin(u.ViewerLogin, bots) {
			continue
		}
		u.Secret = secret != 0
		u.RarityPercent = rarityPct(counts[u.AchievementID], activeViewers)
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) ListViewerUnlocks(ctx context.Context, login string, bots BotChecker, activeViewers int) ([]ViewerUnlock, error) {
	nl := normalizeLogin(login)
	if nl == "" {
		return []ViewerUnlock{}, nil
	}
	counts, err := s.loadUnlockCounts(ctx, bots)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT va.achievement_id, a.title, a.description, a.icon, a.tier, a.secret,
		       va.viewer_login, va.viewer_name, va.progress, va.unlocked_at
		FROM viewer_achievements va
		JOIN achievements a ON a.id = va.achievement_id
		WHERE va.viewer_login = ?
		ORDER BY va.unlocked_at DESC
	`, nl)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ViewerUnlock{}
	for rows.Next() {
		var (
			u      ViewerUnlock
			secret int
		)
		if err := rows.Scan(&u.AchievementID, &u.Title, &u.Description, &u.Icon, &u.Tier, &secret, &u.ViewerLogin, &u.ViewerName, &u.Progress, &u.UnlockedAt); err != nil {
			return nil, err
		}
		u.Secret = secret != 0
		u.RarityPercent = rarityPct(counts[u.AchievementID], activeViewers)
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) ListUnlocksSince(ctx context.Context, since time.Time, limit int, bots BotChecker) ([]ViewerUnlock, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if since.IsZero() {
		rows, err = s.db.QueryContext(ctx, `
			SELECT va.achievement_id, a.title, a.description, a.icon, a.tier, a.secret,
			       va.viewer_login, va.viewer_name, va.progress, va.unlocked_at
			FROM viewer_achievements va
			JOIN achievements a ON a.id = va.achievement_id
			ORDER BY va.unlocked_at DESC
			LIMIT ?
		`, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT va.achievement_id, a.title, a.description, a.icon, a.tier, a.secret,
			       va.viewer_login, va.viewer_name, va.progress, va.unlocked_at
			FROM viewer_achievements va
			JOIN achievements a ON a.id = va.achievement_id
			WHERE va.unlocked_at >= ?
			ORDER BY va.unlocked_at DESC
			LIMIT ?
		`, since.UTC().Format(time.RFC3339), limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ViewerUnlock{}
	for rows.Next() {
		var (
			u      ViewerUnlock
			secret int
		)
		if err := rows.Scan(&u.AchievementID, &u.Title, &u.Description, &u.Icon, &u.Tier, &secret, &u.ViewerLogin, &u.ViewerName, &u.Progress, &u.UnlockedAt); err != nil {
			return nil, err
		}
		if isExcludedLogin(u.ViewerLogin, bots) {
			continue
		}
		u.Secret = secret != 0
		out = append(out, u)
	}
	return out, rows.Err()
}
