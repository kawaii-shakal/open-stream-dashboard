package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
)

type Options struct {
	DataDir                string
	AppVersion             string
	MaxAutoBackups         int
	AutoBackupInterval     time.Duration
	AutoBackupInitialDelay time.Duration
	DisableAutoBackup      bool
	Now                    func() time.Time
}

type Service struct {
	ctx        context.Context
	db         *sql.DB
	bus        *events.Bus
	opts       Options
	backupsDir string
	opMu       sync.Mutex
}

func Register(ctx context.Context, mux *http.ServeMux, db *sql.DB, bus *events.Bus, opts Options) *Service {
	svc := NewService(ctx, db, bus, opts)
	svc.Start()
	mux.HandleFunc("GET /backups", svc.handleList)
	mux.HandleFunc("POST /backups/create", svc.handleCreate)
	mux.HandleFunc("POST /backups/restore", svc.handleRestore)
	mux.HandleFunc("GET /backups/{id}/download", svc.handleDownload)
	mux.HandleFunc("DELETE /backups/{id}", svc.handleDelete)
	return svc
}

func NewService(ctx context.Context, db *sql.DB, bus *events.Bus, opts Options) *Service {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.AppVersion == "" {
		opts.AppVersion = "dev"
	}
	if opts.MaxAutoBackups <= 0 {
		opts.MaxAutoBackups = DefaultMaxAutoBackups
	}
	if opts.AutoBackupInterval <= 0 {
		opts.AutoBackupInterval = DefaultAutoInterval
	}
	if opts.AutoBackupInitialDelay <= 0 {
		opts.AutoBackupInitialDelay = DefaultAutoInitialWait
	}
	backupsDir := ""
	if opts.DataDir != "" {
		backupsDir = filepath.Join(opts.DataDir, "backups")
	} else {
		backupsDir = filepath.Join(os.TempDir(), "osd-backups")
	}
	return &Service{
		ctx:        ctx,
		db:         db,
		bus:        bus,
		opts:       opts,
		backupsDir: backupsDir,
	}
}

func (s *Service) Start() {
	if s.opts.DisableAutoBackup || s.db == nil {
		return
	}
	go s.autoBackupLoop()
}

func (s *Service) BackupsDir() string {
	return s.backupsDir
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

func newBackupID(kind string, now time.Time) string {
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	k := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(kind)), "_", "-")
	if k == "" {
		k = KindManual
	}
	return fmt.Sprintf("backup-%s-%s-%s", now.UTC().Format("20060102-150405"), k, hex.EncodeToString(rb[:]))
}

func (s *Service) listBackupsLocked() ([]BackupInfo, error) {
	entries, err := os.ReadDir(s.backupsDir)
	if errors.Is(err, os.ErrNotExist) {
		return []BackupInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]BackupInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".zip") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".zip")
		info, err := readBackupInfo(s.backupsDir, id)
		if err != nil {
			continue
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Manifest.CreatedAt != out[j].Manifest.CreatedAt {
			return out[i].Manifest.CreatedAt > out[j].Manifest.CreatedAt
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

func (s *Service) ListBackups() ([]BackupInfo, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	return s.listBackupsLocked()
}

func (s *Service) pruneAutoBackupsLocked() {
	list, err := s.listBackupsLocked()
	if err != nil {
		return
	}
	autoCount := 0
	for _, b := range list {
		if b.Manifest.Kind != KindAuto {
			continue
		}
		autoCount++
		if autoCount > s.opts.MaxAutoBackups {
			_ = os.Remove(filepath.Join(s.backupsDir, b.FileName))
		}
	}
}

func (s *Service) CreateBackup(ctx context.Context, kind string, portable bool, note string) (BackupInfo, error) {
	cleanNote := clampRunes(note, maxNoteRunes)
	if hasControlChar(cleanNote) {
		return BackupInfo{}, fmt.Errorf("%w: control characters in note", ErrInvalidInput)
	}
	if portable && kind == KindManual {
		kind = KindPortable
	}
	if kind == "" {
		kind = KindManual
	}
	now := s.opts.Now().UTC()
	id := newBackupID(kind, now)

	s.opMu.Lock()
	info, err := buildArchive(ctx, s.db, s.opts.DataDir, s.backupsDir, id, kind, s.opts.AppVersion, cleanNote, portable, now)
	if err == nil && kind == KindAuto {
		s.pruneAutoBackupsLocked()
	}
	s.opMu.Unlock()
	if err != nil {
		return BackupInfo{}, err
	}
	s.publish("backup.updated", map[string]any{"action": "created", "id": info.ID, "kind": info.Manifest.Kind})
	return info, nil
}

func normalizeSections(requested []string) ([]string, []string, error) {
	if len(requested) == 0 {
		all := make([]string, 0, len(allSections))
		for _, sec := range allSections {
			all = append(all, sec.ID)
		}
		return all, []string{}, nil
	}
	seen := make(map[string]bool, len(requested))
	selected := make([]string, 0, len(requested))
	for _, raw := range requested {
		id := strings.ToLower(strings.TrimSpace(raw))
		if id == "" {
			continue
		}
		if _, ok := SectionByID(id); !ok {
			return nil, nil, fmt.Errorf("%w: unknown section %q", ErrInvalidInput, raw)
		}
		if !seen[id] {
			seen[id] = true
			selected = append(selected, id)
		}
	}
	if len(selected) == 0 {
		return nil, nil, fmt.Errorf("%w: select at least one section", ErrInvalidInput)
	}
	skipped := make([]string, 0, len(allSections))
	for _, sec := range allSections {
		if !seen[sec.ID] {
			skipped = append(skipped, sec.ID)
		}
	}
	return selected, skipped, nil
}

func computeReauthRequired(manifest Manifest, restored []string) []string {
	if !manifest.SecretsExcluded {
		return []string{}
	}
	out := make([]string, 0, 4)
	seen := make(map[string]bool, 4)
	for _, secID := range restored {
		bucket, ok := sectionSecretBucket[secID]
		if !ok {
			continue
		}
		if len(manifest.StrippedSecrets) == 0 || slices.Contains(manifest.StrippedSecrets, bucket) {
			if !seen[bucket] {
				seen[bucket] = true
				out = append(out, bucket)
			}
		}
	}
	return out
}

func (s *Service) RestoreByID(ctx context.Context, id string, sections []string) (RestoreResult, error) {
	if !IsValidBackupID(id) {
		return RestoreResult{}, ErrNotFound
	}
	archivePath := filepath.Join(s.backupsDir, id+".zip")
	if _, err := os.Stat(archivePath); err != nil {
		return RestoreResult{}, ErrNotFound
	}
	return s.RestoreFromArchivePath(ctx, archivePath, sections)
}

func (s *Service) RestoreFromArchivePath(ctx context.Context, archivePath string, sections []string) (RestoreResult, error) {
	selected, skipped, err := normalizeSections(sections)
	if err != nil {
		return RestoreResult{}, err
	}

	s.opMu.Lock()
	currentSchema, err := readUserVersion(ctx, s.db)
	if err != nil {
		s.opMu.Unlock()
		return RestoreResult{}, err
	}
	// Verify archive integrity, paths, checksums, and SQLite health BEFORE touching live data or creating a snapshot.
	stageDir, manifest, err := verifyAndExtractArchive(ctx, archivePath, currentSchema)
	if err != nil {
		s.opMu.Unlock()
		return RestoreResult{}, err
	}
	defer os.RemoveAll(stageDir)

	now := s.opts.Now().UTC()
	safetyID := newBackupID(KindPreRestore, now)
	safetyInfo, err := buildArchive(ctx, s.db, s.opts.DataDir, s.backupsDir, safetyID, KindPreRestore, s.opts.AppVersion, "Автоматическая копия перед восстановлением", false, now)
	if err != nil {
		s.opMu.Unlock()
		return RestoreResult{}, fmt.Errorf("pre-restore safety backup failed: %w", err)
	}

	srcDBPath := filepath.Join(stageDir, dbEntryName)
	counts, err := restoreTables(ctx, s.db, srcDBPath, selected)
	if err != nil {
		s.opMu.Unlock()
		return RestoreResult{}, err
	}
	for _, secID := range selected {
		sec, ok := SectionByID(secID)
		if !ok || sec.AssetDir == "" {
			continue
		}
		if err := restoreAssetDir(s.opts.DataDir, stageDir, sec.AssetDir); err != nil {
			s.opMu.Unlock()
			return RestoreResult{}, err
		}
	}
	s.opMu.Unlock()

	res := RestoreResult{
		RestoredSections: selected,
		SkippedSections:  skipped,
		SafetyBackupID:   safetyInfo.ID,
		Portable:         manifest.Portable,
		SecretsExcluded:  manifest.SecretsExcluded,
		ReauthRequired:   computeReauthRequired(manifest, selected),
		TableCounts:      counts,
	}
	s.publish("backup.restored", res)
	s.publish("backup.updated", map[string]any{"action": "restored", "safetyBackupId": safetyInfo.ID})
	return res, nil
}

func (s *Service) DeleteBackup(id string) error {
	if !IsValidBackupID(id) {
		return ErrNotFound
	}
	s.opMu.Lock()
	target := filepath.Join(s.backupsDir, id+".zip")
	if _, err := os.Stat(target); err != nil {
		s.opMu.Unlock()
		return ErrNotFound
	}
	err := os.Remove(target)
	s.opMu.Unlock()
	if err != nil {
		return err
	}
	s.publish("backup.updated", map[string]any{"action": "deleted", "id": id})
	return nil
}

func (s *Service) maybeRunAutoBackup() {
	if s.ctx.Err() != nil {
		return
	}
	list, err := s.ListBackups()
	if err != nil {
		return
	}
	now := s.opts.Now().UTC()
	for _, b := range list {
		if b.Manifest.Kind != KindAuto {
			continue
		}
		if ts, perr := time.Parse(time.RFC3339, b.Manifest.CreatedAt); perr == nil {
			if now.Sub(ts) < s.opts.AutoBackupInterval {
				return
			}
		}
		break
	}
	_, _ = s.CreateBackup(s.ctx, KindAuto, false, "Автоматический ежедневный бэкап")
}

func (s *Service) autoBackupLoop() {
	wait := time.NewTimer(s.opts.AutoBackupInitialDelay)
	select {
	case <-s.ctx.Done():
		wait.Stop()
		return
	case <-wait.C:
	}
	s.maybeRunAutoBackup()

	tickEvery := time.Hour
	if s.opts.AutoBackupInterval < tickEvery {
		tickEvery = s.opts.AutoBackupInterval
	}
	if tickEvery < 10*time.Millisecond {
		tickEvery = 10 * time.Millisecond
	}
	ticker := time.NewTicker(tickEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.maybeRunAutoBackup()
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, ErrInvalidInput), errors.Is(err, ErrInvalidArchive), errors.Is(err, ErrChecksumMismatch), errors.Is(err, ErrSchemaTooNew):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) {
	backups, err := s.ListBackups()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"backups":    backups,
		"sections":   AllSections(),
		"backupsDir": s.backupsDir,
		"retention":  s.opts.MaxAutoBackups,
	})
}

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var req CreateRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, 16384))
	if err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
	}
	kind := KindManual
	if req.Portable {
		kind = KindPortable
	}
	info, err := s.CreateBackup(r.Context(), kind, req.Portable, req.Note)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, info)
}

func (s *Service) handleRestore(w http.ResponseWriter, r *http.Request) {
	ct := r.Header.Get("Content-Type")
	mediaType, _, _ := mime.ParseMediaType(ct)

	if mediaType == "multipart/form-data" {
		r.Body = http.MaxBytesReader(w, r.Body, MaxArchiveBytes+1<<20)
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, "invalid multipart upload", http.StatusBadRequest)
			return
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "missing backup file", http.StatusBadRequest)
			return
		}
		defer file.Close()

		tmp, err := os.CreateTemp("", "osd-upload-backup-*.zip")
		if err != nil {
			writeError(w, err)
			return
		}
		tmpPath := tmp.Name()
		defer os.Remove(tmpPath)
		n, cerr := io.Copy(tmp, io.LimitReader(file, MaxArchiveBytes+1))
		closeErr := tmp.Close()
		if cerr != nil || closeErr != nil {
			http.Error(w, "failed reading backup upload", http.StatusBadRequest)
			return
		}
		if n > MaxArchiveBytes {
			http.Error(w, "backup archive too large", http.StatusRequestEntityTooLarge)
			return
		}

		var sections []string
		for _, part := range strings.Split(r.FormValue("sections"), ",") {
			if p := strings.TrimSpace(part); p != "" {
				sections = append(sections, p)
			}
		}
		res, err := s.RestoreFromArchivePath(r.Context(), tmpPath, sections)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}

	defer r.Body.Close()
	var req RestoreRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	res, err := s.RestoreByID(r.Context(), req.BackupID, req.Sections)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleDownload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !IsValidBackupID(id) {
		http.Error(w, ErrNotFound.Error(), http.StatusNotFound)
		return
	}
	root, err := os.OpenRoot(s.backupsDir)
	if err != nil {
		http.Error(w, ErrNotFound.Error(), http.StatusNotFound)
		return
	}
	defer root.Close()
	fileName := id + ".zip"
	f, err := root.Open(fileName)
	if err != nil {
		http.Error(w, ErrNotFound.Error(), http.StatusNotFound)
		return
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		http.Error(w, ErrNotFound.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+fileName+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, fileName, stat.ModTime(), f)
}

func (s *Service) handleDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.DeleteBackup(id); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
