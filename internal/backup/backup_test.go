package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kawaii-shakal/open-stream-dashboard/internal/events"
	"github.com/kawaii-shakal/open-stream-dashboard/internal/storage"
)

func openTestEnv(t *testing.T) (db *sql.DB, dataDir string) {
	t.Helper()
	dataDir = t.TempDir()
	db, err := storage.Open(filepath.Join(dataDir, "open-stream-dashboard.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, dataDir
}

func writeAssetFile(t *testing.T, base, rel, content string) {
	t.Helper()
	full := filepath.Join(base, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readZipFile(t *testing.T, zipPath, name string) []byte {
	t.Helper()
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			b, err := io.ReadAll(rc)
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
	}
	t.Fatalf("entry %q not found in %s", name, zipPath)
	return nil
}

func TestBackupSelectiveRestoreRoundTripAndSafetySnapshot(t *testing.T) {
	ctx := context.Background()
	db, dataDir := openTestEnv(t)

	// Seed DB tables + themes + media.
	if err := storage.Set(ctx, db, "fontSize", "20"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO chat_messages (id, source, author, login, color, text, timestamp, kind) VALUES ('m1','demo','Alice','alice','#fff','old msg','2026-12-31T10:00:00Z','chat')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO donations (id, provider, external_id, donor_name, amount, currency, amount_base, message, created_at) VALUES ('d1','da','ext1','OldDonor',500,'RUB',500,'hi','2026-12-31T10:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO counters (id, name, current_value, created_at, updated_at) VALUES ('c1','Deaths',5,'2026-12-31T10:00:00Z','2026-12-31T10:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	writeAssetFile(t, dataDir, "themes/chat/demo/index.html", "<html>old-theme</html>")
	writeAssetFile(t, dataDir, "media/alerts/ping.wav", "old-wav")

	svc := NewService(ctx, db, new(events.Bus), Options{
		DataDir:           dataDir,
		AppVersion:        "test-1.0",
		DisableAutoBackup: true,
	})
	info, err := svc.CreateBackup(ctx, KindManual, false, "before changes")
	if err != nil {
		t.Fatalf("CreateBackup failed: %v", err)
	}
	if info.Manifest.SchemaVersion != 16 || info.Manifest.TableCounts["donations"] != 1 {
		t.Fatalf("unexpected manifest: %+v", info.Manifest)
	}

	// Mutate every seeded section.
	if err := storage.Set(ctx, db, "fontSize", "32"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO chat_messages (id, source, author, login, color, text, timestamp, kind) VALUES ('m2','demo','Bob','bob','#fff','new msg','2026-12-31T11:00:00Z','chat')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO donations (id, provider, external_id, donor_name, amount, currency, amount_base, message, created_at) VALUES ('d2','da','ext2','NewDonor',999,'RUB',999,'new','2026-12-31T11:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE counters SET current_value = 99 WHERE id = 'c1'`); err != nil {
		t.Fatal(err)
	}
	writeAssetFile(t, dataDir, "themes/chat/demo/index.html", "<html>new-theme</html>")
	writeAssetFile(t, dataDir, "media/alerts/ping.wav", "new-wav")

	// Restore ONLY donations + themes.
	res, err := svc.RestoreByID(ctx, info.ID, []string{"donations", "themes"})
	if err != nil {
		t.Fatalf("RestoreByID failed: %v", err)
	}
	if !slices.Equal(res.RestoredSections, []string{"donations", "themes"}) {
		t.Fatalf("unexpected restored sections: %v", res.RestoredSections)
	}
	if res.SafetyBackupID == "" {
		t.Fatal("expected pre-restore safety backup ID")
	}

	// Selected sections reverted.
	var donCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM donations`).Scan(&donCount); err != nil || donCount != 1 {
		t.Fatalf("donations count = %d, err = %v; want 1", donCount, err)
	}
	themeData, err := os.ReadFile(filepath.Join(dataDir, "themes/chat/demo/index.html"))
	if err != nil || string(themeData) != "<html>old-theme</html>" {
		t.Fatalf("theme content = %q, %v; want old-theme", string(themeData), err)
	}

	// Unselected sections preserved their newer live values.
	if font, _ := storage.Get(ctx, db, "fontSize"); font != "32" {
		t.Fatalf("fontSize = %q, want 32", font)
	}
	var msgCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM chat_messages`).Scan(&msgCount); err != nil || msgCount != 2 {
		t.Fatalf("chat_messages count = %d, err = %v; want 2", msgCount, err)
	}
	var deaths float64
	if err := db.QueryRow(`SELECT current_value FROM counters WHERE id = 'c1'`).Scan(&deaths); err != nil || deaths != 99 {
		t.Fatalf("counter value = %v, err = %v; want 99", deaths, err)
	}
	mediaData, err := os.ReadFile(filepath.Join(dataDir, "media/alerts/ping.wav"))
	if err != nil || string(mediaData) != "new-wav" {
		t.Fatalf("media content = %q, %v; want new-wav", string(mediaData), err)
	}

	// Pre-restore safety snapshot exists and is readable.
	safety, err := readBackupInfo(svc.BackupsDir(), res.SafetyBackupID)
	if err != nil || safety.Manifest.Kind != KindPreRestore || safety.Manifest.TableCounts["donations"] != 2 {
		t.Fatalf("unexpected safety snapshot: %+v, err=%v", safety, err)
	}
}

func TestBackupPortableExcludesDPAPISecretsAndPromptsReauth(t *testing.T) {
	ctx := context.Background()
	db, dataDir := openTestEnv(t)

	const (
		secretTwitch = "DPAPI_SECRET_TWITCH_BLOB_999"
		secretYandex = "DPAPI_SECRET_YANDEX_BLOB_888"
		secretDon    = "DPAPI_SECRET_DONATION_BLOB_777"
		secretOBS    = "DPAPI_SECRET_OBS_BLOB_666"
	)

	if err := storage.Set(ctx, db, "twitch.client", "publicclientid123"); err != nil {
		t.Fatal(err)
	}
	if err := storage.Set(ctx, db, "twitch.session", secretTwitch); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tts_settings (id, yandex_key_sealed) VALUES (1, ?)`, secretYandex); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO donation_providers (provider, enabled, secret_sealed) VALUES ('da', 1, ?)`, secretDon); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO obs_profiles (id, name, password_sealed, created_at, updated_at) VALUES ('p1', 'Main', ?, '2026-12-31T00:00:00Z', '2026-12-31T00:00:00Z')`, secretOBS); err != nil {
		t.Fatal(err)
	}

	svc := NewService(ctx, db, nil, Options{DataDir: dataDir, DisableAutoBackup: true})
	info, err := svc.CreateBackup(ctx, KindPortable, true, "migrate to new pc")
	if err != nil {
		t.Fatalf("CreateBackup portable failed: %v", err)
	}
	if !info.Manifest.Portable || !info.Manifest.SecretsExcluded {
		t.Fatalf("expected portable manifest flags, got %+v", info.Manifest)
	}
	for _, bucket := range []string{"twitch", "tts_yandex", "donations", "obs"} {
		if !slices.Contains(info.Manifest.StrippedSecrets, bucket) {
			t.Fatalf("missing stripped secret bucket %q in %v", bucket, info.Manifest.StrippedSecrets)
		}
	}

	// Verify scrubbed raw database bytes contain ZERO traces of any sealed blob.
	rawDB := readZipFile(t, filepath.Join(svc.BackupsDir(), info.FileName), dbEntryName)
	for _, secret := range []string{secretTwitch, secretYandex, secretDon, secretOBS} {
		if bytes.Contains(rawDB, []byte(secret)) {
			t.Fatalf("portable archive database.db still contains raw secret bytes %q", secret)
		}
	}

	// Restore into a fresh DB and confirm public client ID survived while re-auth is prompted for all 4 buckets.
	freshDB, freshDir := openTestEnv(t)
	freshSvc := NewService(ctx, freshDB, nil, Options{DataDir: freshDir, DisableAutoBackup: true})
	res, err := freshSvc.RestoreFromArchivePath(ctx, filepath.Join(svc.BackupsDir(), info.FileName), nil)
	if err != nil {
		t.Fatalf("restore portable failed: %v", err)
	}
	if got, _ := storage.Get(ctx, freshDB, "twitch.client"); got != "publicclientid123" {
		t.Fatalf("twitch.client = %q, want publicclientid123", got)
	}
	if _, err := storage.Get(ctx, freshDB, "twitch.session"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected twitch.session absent, got err=%v", err)
	}
	for _, bucket := range []string{"twitch", "tts_yandex", "donations", "obs"} {
		if !slices.Contains(res.ReauthRequired, bucket) {
			t.Fatalf("expected reauthRequired to contain %q, got %v", bucket, res.ReauthRequired)
		}
	}
}

func TestBackupVerifyRejectsTamperedChecksumAndTraversal(t *testing.T) {
	ctx := context.Background()
	db, dataDir := openTestEnv(t)
	if err := storage.Set(ctx, db, "fontSize", "22"); err != nil {
		t.Fatal(err)
	}
	svc := NewService(ctx, db, nil, Options{DataDir: dataDir, DisableAutoBackup: true})
	info, err := svc.CreateBackup(ctx, KindManual, false, "good")
	if err != nil {
		t.Fatal(err)
	}
	origPath := filepath.Join(svc.BackupsDir(), info.FileName)

	// Helper to clone archive with custom callback.
	rewriteZip := func(dst string, mutate func(name string, data []byte) (string, []byte, bool)) {
		t.Helper()
		zr, err := zip.OpenReader(origPath)
		if err != nil {
			t.Fatal(err)
		}
		defer zr.Close()
		out, err := os.Create(dst)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(out)
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatal(err)
			}
			name, data, skip := mutate(f.Name, b)
			if skip {
				continue
			}
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write(data)
		}
		_ = zw.Close()
		_ = out.Close()
	}

	// 1. Tampered database.db byte triggers ErrChecksumMismatch without creating safety snapshot.
	tampered := filepath.Join(t.TempDir(), "tampered.zip")
	rewriteZip(tampered, func(name string, data []byte) (string, []byte, bool) {
		if name == dbEntryName && len(data) > 200 {
			data[200] ^= 0xff
		}
		return name, data, false
	})
	if _, err := svc.RestoreFromArchivePath(ctx, tampered, []string{"settings"}); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}
	list, _ := svc.ListBackups()
	if len(list) != 1 {
		t.Fatalf("tampered restore should not create safety snapshot; got %d backups", len(list))
	}

	// 2. Traversal entry is rejected.
	trav := filepath.Join(t.TempDir(), "traversal.zip")
	rewriteZip(trav, func(name string, data []byte) (string, []byte, bool) {
		return name, data, false
	})
	// Append malicious ../evil.txt entry.
	f, err := os.Create(trav)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	zr, _ := zip.OpenReader(origPath)
	for _, zf := range zr.File {
		rc, _ := zf.Open()
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		w, _ := zw.Create(zf.Name)
		_, _ = w.Write(b)
	}
	_ = zr.Close()
	ew, _ := zw.Create("../evil.txt")
	_, _ = ew.Write([]byte("boom"))
	_ = zw.Close()
	_ = f.Close()
	if _, err := svc.RestoreFromArchivePath(ctx, trav, nil); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("expected ErrInvalidArchive for traversal, got %v", err)
	}

	// 3. Schema newer than live DB is rejected.
	tooNew := filepath.Join(t.TempDir(), "toonew.zip")
	rewriteZip(tooNew, func(name string, data []byte) (string, []byte, bool) {
		if name == manifestEntryName {
			var m Manifest
			_ = json.Unmarshal(data, &m)
			m.SchemaVersion = 999
			data, _ = json.Marshal(m)
		}
		return name, data, false
	})
	if _, err := svc.RestoreFromArchivePath(ctx, tooNew, nil); !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("expected ErrSchemaTooNew, got %v", err)
	}
}

func TestAutoBackupSchedulerAndRetentionCap(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db, dataDir := openTestEnv(t)

	var clockMu sync.Mutex
	tick := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	nextTime := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		tick = tick.Add(time.Minute)
		return tick
	}
	svc := NewService(ctx, db, nil, Options{
		DataDir:                dataDir,
		MaxAutoBackups:         3,
		AutoBackupInterval:     40 * time.Millisecond,
		AutoBackupInitialDelay: 10 * time.Millisecond,
		Now:                    nextTime,
	})
	// Manual backup must NEVER be pruned by auto-backup retention.
	manual, err := svc.CreateBackup(ctx, KindManual, false, "keep me")
	if err != nil {
		t.Fatal(err)
	}
	svc.Start()

	// Wait until scheduler has created auto backups and pruned to 3.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := svc.ListBackups()
		autoCnt := 0
		for _, b := range list {
			if b.Manifest.Kind == KindAuto {
				autoCnt++
			}
		}
		if autoCnt >= 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()

	// Also explicitly create 12 auto archives and verify default retention cap of 10 on an isolated dir.
	defDB, defDir := openTestEnv(t)
	defTick := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	svcDef := NewService(context.Background(), defDB, nil, Options{
		DataDir:           defDir,
		DisableAutoBackup: true,
		Now: func() time.Time {
			defTick = defTick.Add(time.Minute)
			return defTick
		},
	})
	defManual, err := svcDef.CreateBackup(context.Background(), KindManual, false, "keep default")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		if _, err := svcDef.CreateBackup(context.Background(), KindAuto, false, "auto"); err != nil {
			t.Fatal(err)
		}
	}
	list, err := svcDef.ListBackups()
	if err != nil {
		t.Fatal(err)
	}
	autoCount := 0
	manualFound := false
	for _, b := range list {
		if b.Manifest.Kind == KindAuto {
			autoCount++
		}
		if b.ID == defManual.ID {
			manualFound = true
		}
	}
	if autoCount != DefaultMaxAutoBackups {
		t.Fatalf("auto backup count = %d, want %d", autoCount, DefaultMaxAutoBackups)
	}
	if !manualFound {
		t.Fatal("manual backup was incorrectly pruned")
	}
	// Ensure first scheduler's manual backup was also preserved.
	firstList, err := svc.ListBackups()
	if err != nil {
		t.Fatal(err)
	}
	firstManualFound := false
	for _, b := range firstList {
		if b.ID == manual.ID {
			firstManualFound = true
		}
	}
	if !firstManualFound {
		t.Fatal("scheduler manual backup was incorrectly pruned")
	}
}

func TestBackupHTTPCreateDownloadUploadRestoreDelete(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db, dataDir := openTestEnv(t)
	if err := storage.Set(ctx, db, "fontSize", "18"); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	Register(ctx, mux, db, new(events.Bus), Options{
		DataDir:           dataDir,
		DisableAutoBackup: true,
	})

	// Create backup.
	cw := httptest.NewRecorder()
	mux.ServeHTTP(cw, httptest.NewRequest(http.MethodPost, "/backups/create", strings.NewReader(`{"note":"http test"}`)))
	if cw.Code != http.StatusCreated {
		t.Fatalf("POST /backups/create = %d (%s)", cw.Code, cw.Body.String())
	}
	var created BackupInfo
	if err := json.Unmarshal(cw.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	// List backups.
	lw := httptest.NewRecorder()
	mux.ServeHTTP(lw, httptest.NewRequest(http.MethodGet, "/backups", nil))
	if lw.Code != http.StatusOK || !strings.Contains(lw.Body.String(), created.ID) {
		t.Fatalf("GET /backups = %d (%s)", lw.Code, lw.Body.String())
	}

	// Download backup ZIP.
	dw := httptest.NewRecorder()
	mux.ServeHTTP(dw, httptest.NewRequest(http.MethodGet, "/backups/"+created.ID+"/download", nil))
	if dw.Code != http.StatusOK || dw.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("GET download = %d ct=%q", dw.Code, dw.Header().Get("Content-Type"))
	}
	zipBytes := dw.Body.Bytes()

	// Reject traversal download.
	tw := httptest.NewRecorder()
	mux.ServeHTTP(tw, httptest.NewRequest(http.MethodGet, "/backups/..%2Fsecret/download", nil))
	if tw.Code != http.StatusNotFound && tw.Code != http.StatusBadRequest {
		t.Fatalf("traversal download = %d, want 404/400", tw.Code)
	}

	// Mutate setting then upload-restore via multipart/form-data.
	_ = storage.Set(ctx, db, "fontSize", "40")
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("sections", "settings")
	fw, _ := mw.CreateFormFile("file", created.FileName)
	_, _ = fw.Write(zipBytes)
	_ = mw.Close()

	rw := httptest.NewRecorder()
	rreq := httptest.NewRequest(http.MethodPost, "/backups/restore", &mpBuf)
	rreq.Header.Set("Content-Type", mw.FormDataContentType())
	mux.ServeHTTP(rw, rreq)
	if rw.Code != http.StatusOK {
		t.Fatalf("multipart restore = %d (%s)", rw.Code, rw.Body.String())
	}
	if got, _ := storage.Get(ctx, db, "fontSize"); got != "18" {
		t.Fatalf("restored fontSize = %q, want 18", got)
	}

	// Delete backup.
	delW := httptest.NewRecorder()
	mux.ServeHTTP(delW, httptest.NewRequest(http.MethodDelete, "/backups/"+created.ID, nil))
	if delW.Code != http.StatusNoContent {
		t.Fatalf("DELETE backup = %d (%s)", delW.Code, delW.Body.String())
	}
}
