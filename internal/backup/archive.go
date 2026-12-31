package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	manifestEntryName = "manifest.json"
	dbEntryName       = "database.db"
	sqliteHeader      = "SQLite format 3\x00"
)

func readUserVersion(ctx context.Context, db *sql.DB) (int, error) {
	var v int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return 0, err
	}
	return v, nil
}

func listExistingTables(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

func collectTableCounts(ctx context.Context, db *sql.DB) (map[string]int, error) {
	existing, err := listExistingTables(ctx, db)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int)
	for _, sec := range allSections {
		for _, tbl := range sec.Tables {
			if !existing[tbl] {
				continue
			}
			var n int
			if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM "`+tbl+`"`).Scan(&n); err != nil {
				return nil, err
			}
			counts[tbl] = n
		}
	}
	return counts, nil
}

func scrubPortableSecrets(ctx context.Context, snapDB *sql.DB) ([]string, error) {
	existing, err := listExistingTables(ctx, snapDB)
	if err != nil {
		return nil, err
	}
	tx, err := snapDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var stripped []string
	if existing["settings"] {
		res, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key = 'twitch.session'`)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			stripped = append(stripped, "twitch")
		}
	}
	if existing["tts_settings"] {
		res, err := tx.ExecContext(ctx, `UPDATE tts_settings SET yandex_key_sealed = '' WHERE yandex_key_sealed != ''`)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			stripped = append(stripped, "tts_yandex")
		}
	}
	if existing["donation_providers"] {
		res, err := tx.ExecContext(ctx, `UPDATE donation_providers SET secret_sealed = '' WHERE secret_sealed != ''`)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			stripped = append(stripped, "donations")
		}
	}
	if existing["obs_profiles"] {
		res, err := tx.ExecContext(ctx, `UPDATE obs_profiles SET password_sealed = '' WHERE password_sealed != ''`)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			stripped = append(stripped, "obs")
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	// Rewrite freed SQLite pages so scrubbed DPAPI blobs cannot linger inside unallocated space.
	if _, err := snapDB.ExecContext(ctx, `VACUUM`); err != nil {
		return nil, err
	}
	return stripped, nil
}

func snapshotDatabase(ctx context.Context, db *sql.DB, dstPath string, portable bool) (schemaVer int, tableCounts map[string]int, stripped []string, err error) {
	if _, err = db.ExecContext(ctx, `VACUUM INTO ?`, dstPath); err != nil {
		return 0, nil, nil, fmt.Errorf("vacuum into snapshot: %w", err)
	}
	snapDB, err := sql.Open("sqlite", dstPath)
	if err != nil {
		return 0, nil, nil, err
	}
	defer snapDB.Close()
	snapDB.SetMaxOpenConns(1)

	schemaVer, err = readUserVersion(ctx, snapDB)
	if err != nil {
		return 0, nil, nil, err
	}
	if portable {
		stripped, err = scrubPortableSecrets(ctx, snapDB)
		if err != nil {
			return 0, nil, nil, err
		}
	}
	tableCounts, err = collectTableCounts(ctx, snapDB)
	if err != nil {
		return 0, nil, nil, err
	}
	if err := snapDB.Close(); err != nil {
		return 0, nil, nil, err
	}
	return schemaVer, tableCounts, stripped, nil
}

func addFileToZip(zw *zip.Writer, zipPath, diskPath string) (FileEntry, error) {
	f, err := os.Open(diskPath)
	if err != nil {
		return FileEntry{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return FileEntry{}, err
	}
	if info.Size() > MaxEntryBytes {
		return FileEntry{}, fmt.Errorf("%w: file %s exceeds entry limit", ErrInvalidInput, zipPath)
	}
	hdr := &zip.FileHeader{
		Name:     zipPath,
		Method:   zip.Deflate,
		Modified: info.ModTime().UTC(),
	}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return FileEntry{}, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(f, MaxEntryBytes+1))
	if err != nil {
		return FileEntry{}, err
	}
	if n > MaxEntryBytes {
		return FileEntry{}, fmt.Errorf("%w: file %s exceeds entry limit", ErrInvalidInput, zipPath)
	}
	return FileEntry{
		Path:   zipPath,
		Size:   n,
		SHA256: hex.EncodeToString(h.Sum(nil)),
	}, nil
}

func buildArchive(ctx context.Context, db *sql.DB, dataDir, backupsDir, id, kind, appVersion, note string, portable bool, now time.Time) (BackupInfo, error) {
	if err := os.MkdirAll(backupsDir, 0o700); err != nil {
		return BackupInfo{}, err
	}
	tmpDir, err := os.MkdirTemp(backupsDir, ".snap-*")
	if err != nil {
		return BackupInfo{}, err
	}
	defer os.RemoveAll(tmpDir)

	snapPath := filepath.Join(tmpDir, dbEntryName)
	schemaVer, tableCounts, stripped, err := snapshotDatabase(ctx, db, snapPath, portable)
	if err != nil {
		return BackupInfo{}, err
	}

	tmpZipPath := filepath.Join(tmpDir, "archive.zip")
	zf, err := os.OpenFile(tmpZipPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		return BackupInfo{}, err
	}
	zw := zip.NewWriter(zf)

	var entries []FileEntry
	dbEntry, err := addFileToZip(zw, dbEntryName, snapPath)
	if err != nil {
		_ = zw.Close()
		_ = zf.Close()
		return BackupInfo{}, err
	}
	entries = append(entries, dbEntry)

	var totalRaw int64 = dbEntry.Size
	presentSections := make([]string, 0, len(allSections))
	for _, sec := range allSections {
		if sec.AssetDir == "" {
			presentSections = append(presentSections, sec.ID)
			continue
		}
		presentSections = append(presentSections, sec.ID)
		if dataDir == "" {
			continue
		}
		baseDir := filepath.Join(dataDir, sec.AssetDir)
		info, serr := os.Stat(baseDir)
		if serr != nil || !info.IsDir() {
			continue
		}
		walkErr := filepath.WalkDir(baseDir, func(full string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".staging-") {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			if len(entries) >= MaxArchiveFiles {
				return fmt.Errorf("%w: too many files in backup", ErrInvalidArchive)
			}
			rel, rerr := filepath.Rel(baseDir, full)
			if rerr != nil {
				return rerr
			}
			zipRel := path.Join("files", sec.AssetDir, filepath.ToSlash(rel))
			fe, aerr := addFileToZip(zw, zipRel, full)
			if aerr != nil {
				return aerr
			}
			totalRaw += fe.Size
			if totalRaw > MaxUncompressedBytes {
				return fmt.Errorf("%w: uncompressed backup exceeds limit", ErrInvalidArchive)
			}
			entries = append(entries, fe)
			return nil
		})
		if walkErr != nil {
			_ = zw.Close()
			_ = zf.Close()
			return BackupInfo{}, walkErr
		}
	}

	manifest := Manifest{
		FormatVersion:   FormatVersion,
		ID:              id,
		Kind:            kind,
		CreatedAt:       now.UTC().Format(time.RFC3339),
		AppVersion:      appVersion,
		SchemaVersion:   schemaVer,
		Portable:        portable,
		SecretsExcluded: portable,
		StrippedSecrets: stripped,
		Note:            note,
		Sections:        presentSections,
		TableCounts:     tableCounts,
		Files:           entries,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		_ = zw.Close()
		_ = zf.Close()
		return BackupInfo{}, err
	}
	mw, err := zw.CreateHeader(&zip.FileHeader{
		Name:     manifestEntryName,
		Method:   zip.Deflate,
		Modified: now.UTC(),
	})
	if err != nil {
		_ = zw.Close()
		_ = zf.Close()
		return BackupInfo{}, err
	}
	if _, err := mw.Write(manifestBytes); err != nil {
		_ = zw.Close()
		_ = zf.Close()
		return BackupInfo{}, err
	}
	if err := zw.Close(); err != nil {
		_ = zf.Close()
		return BackupInfo{}, err
	}
	stat, err := zf.Stat()
	if err != nil {
		_ = zf.Close()
		return BackupInfo{}, err
	}
	sizeBytes := stat.Size()
	if err := zf.Close(); err != nil {
		return BackupInfo{}, err
	}
	if sizeBytes > MaxArchiveBytes {
		return BackupInfo{}, fmt.Errorf("%w: archive exceeds size limit", ErrInvalidArchive)
	}

	fileName := id + ".zip"
	finalPath := filepath.Join(backupsDir, fileName)
	if err := os.Rename(tmpZipPath, finalPath); err != nil {
		return BackupInfo{}, err
	}
	return BackupInfo{
		ID:        id,
		FileName:  fileName,
		SizeBytes: sizeBytes,
		Manifest:  manifest,
	}, nil
}

func readBackupInfo(backupsDir, id string) (BackupInfo, error) {
	if !IsValidBackupID(id) {
		return BackupInfo{}, ErrNotFound
	}
	root, err := os.OpenRoot(backupsDir)
	if err != nil {
		return BackupInfo{}, ErrNotFound
	}
	defer root.Close()

	fileName := id + ".zip"
	f, err := root.Open(fileName)
	if err != nil {
		return BackupInfo{}, ErrNotFound
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return BackupInfo{}, ErrNotFound
	}
	zr, err := zip.NewReader(f, stat.Size())
	if err != nil {
		return BackupInfo{}, fmt.Errorf("%w: unreadable zip", ErrInvalidArchive)
	}
	manifest, err := readManifestFromZip(zr)
	if err != nil {
		return BackupInfo{}, err
	}
	return BackupInfo{
		ID:        id,
		FileName:  fileName,
		SizeBytes: stat.Size(),
		Manifest:  manifest,
	}, nil
}

func readManifestFromZip(zr *zip.Reader) (Manifest, error) {
	for _, zf := range zr.File {
		if zf.Name != manifestEntryName {
			continue
		}
		if zf.UncompressedSize64 > 4<<20 {
			return Manifest{}, fmt.Errorf("%w: manifest too large", ErrInvalidArchive)
		}
		rc, err := zf.Open()
		if err != nil {
			return Manifest{}, fmt.Errorf("%w: cannot open manifest", ErrInvalidArchive)
		}
		defer rc.Close()
		var m Manifest
		if err := json.NewDecoder(io.LimitReader(rc, 4<<20)).Decode(&m); err != nil {
			return Manifest{}, fmt.Errorf("%w: invalid manifest json", ErrInvalidArchive)
		}
		return m, nil
	}
	return Manifest{}, fmt.Errorf("%w: missing manifest.json", ErrInvalidArchive)
}

func validateArchiveRelPath(raw string) ([]string, bool) {
	if raw == "" || strings.ContainsRune(raw, '\\') || strings.ContainsRune(raw, '\x00') {
		return nil, false
	}
	if strings.HasPrefix(raw, "/") || (len(raw) >= 2 && raw[1] == ':') {
		return nil, false
	}
	segs := strings.Split(raw, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return nil, false
		}
	}
	return segs, true
}

func verifyAndExtractArchive(ctx context.Context, archivePath string, currentSchemaVersion int) (stageDir string, manifest Manifest, err error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", Manifest{}, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return "", Manifest{}, fmt.Errorf("%w: invalid archive file", ErrInvalidArchive)
	}
	if stat.Size() <= 0 || stat.Size() > MaxArchiveBytes {
		return "", Manifest{}, fmt.Errorf("%w: archive size out of bounds", ErrInvalidArchive)
	}
	zr, err := zip.NewReader(f, stat.Size())
	if err != nil {
		return "", Manifest{}, fmt.Errorf("%w: invalid zip archive", ErrInvalidArchive)
	}
	if len(zr.File) > MaxArchiveFiles+1 {
		return "", Manifest{}, fmt.Errorf("%w: too many files in archive", ErrInvalidArchive)
	}

	manifest, err = readManifestFromZip(zr)
	if err != nil {
		return "", Manifest{}, err
	}
	if manifest.FormatVersion != FormatVersion {
		return "", Manifest{}, fmt.Errorf("%w: unsupported format version %d", ErrInvalidArchive, manifest.FormatVersion)
	}
	if manifest.SchemaVersion <= 0 {
		return "", Manifest{}, fmt.Errorf("%w: invalid schema version %d", ErrInvalidArchive, manifest.SchemaVersion)
	}
	if manifest.SchemaVersion > currentSchemaVersion {
		return "", Manifest{}, fmt.Errorf("%w: archive v%d > current v%d", ErrSchemaTooNew, manifest.SchemaVersion, currentSchemaVersion)
	}

	expected := make(map[string]FileEntry, len(manifest.Files))
	for _, fe := range manifest.Files {
		if _, ok := validateArchiveRelPath(fe.Path); !ok {
			return "", Manifest{}, fmt.Errorf("%w: unsafe manifest path %q", ErrInvalidArchive, fe.Path)
		}
		if fe.Path != dbEntryName && !strings.HasPrefix(fe.Path, "files/themes/") && !strings.HasPrefix(fe.Path, "files/media/") {
			return "", Manifest{}, fmt.Errorf("%w: unexpected manifest path %q", ErrInvalidArchive, fe.Path)
		}
		if fe.Size < 0 || fe.Size > MaxEntryBytes {
			return "", Manifest{}, fmt.Errorf("%w: invalid file size for %q", ErrInvalidArchive, fe.Path)
		}
		key := strings.ToLower(fe.Path)
		if _, dup := expected[key]; dup {
			return "", Manifest{}, fmt.Errorf("%w: duplicate manifest entry %q", ErrInvalidArchive, fe.Path)
		}
		expected[key] = fe
	}
	if _, ok := expected[dbEntryName]; !ok {
		return "", Manifest{}, fmt.Errorf("%w: missing database.db in manifest", ErrInvalidArchive)
	}

	stageDir, err = os.MkdirTemp("", "osd-restore-*")
	if err != nil {
		return "", Manifest{}, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(stageDir)
		}
	}()

	seen := make(map[string]struct{}, len(expected))
	var totalBytes int64
	for _, zf := range zr.File {
		if zf.Mode()&os.ModeSymlink != 0 {
			return "", Manifest{}, fmt.Errorf("%w: symlinks are not allowed", ErrInvalidArchive)
		}
		if zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/") {
			continue
		}
		if zf.Name == manifestEntryName {
			continue
		}
		segs, ok := validateArchiveRelPath(zf.Name)
		if !ok {
			return "", Manifest{}, fmt.Errorf("%w: unsafe zip entry %q", ErrInvalidArchive, zf.Name)
		}
		key := strings.ToLower(zf.Name)
		if _, dup := seen[key]; dup {
			return "", Manifest{}, fmt.Errorf("%w: duplicate zip entry %q", ErrInvalidArchive, zf.Name)
		}
		fe, ok := expected[key]
		if !ok || fe.Path != zf.Name {
			return "", Manifest{}, fmt.Errorf("%w: unexpected entry %q not in manifest", ErrChecksumMismatch, zf.Name)
		}
		seen[key] = struct{}{}

		dst := filepath.Join(stageDir, filepath.Join(segs...))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return "", Manifest{}, err
		}
		rc, err := zf.Open()
		if err != nil {
			return "", Manifest{}, fmt.Errorf("%w: cannot read entry %q", ErrInvalidArchive, zf.Name)
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			_ = rc.Close()
			return "", Manifest{}, err
		}
		h := sha256.New()
		n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(rc, MaxEntryBytes+1))
		closeOutErr := out.Close()
		_ = rc.Close()
		if copyErr != nil || closeOutErr != nil {
			return "", Manifest{}, fmt.Errorf("%w: failed writing %q", ErrInvalidArchive, zf.Name)
		}
		totalBytes += n
		if n > MaxEntryBytes || totalBytes > MaxUncompressedBytes {
			return "", Manifest{}, fmt.Errorf("%w: archive exceeds uncompressed limit", ErrInvalidArchive)
		}
		gotHash := hex.EncodeToString(h.Sum(nil))
		if n != fe.Size || !strings.EqualFold(gotHash, fe.SHA256) {
			return "", Manifest{}, fmt.Errorf("%w: %s", ErrChecksumMismatch, zf.Name)
		}
	}

	if len(seen) != len(expected) {
		return "", Manifest{}, fmt.Errorf("%w: archive is missing manifest entries", ErrChecksumMismatch)
	}

	dbPath := filepath.Join(stageDir, dbEntryName)
	hdr := make([]byte, len(sqliteHeader))
	dbf, err := os.Open(dbPath)
	if err != nil {
		return "", Manifest{}, fmt.Errorf("%w: missing database.db", ErrInvalidArchive)
	}
	_, rerr := io.ReadFull(dbf, hdr)
	_ = dbf.Close()
	if rerr != nil || !bytes.Equal(hdr, []byte(sqliteHeader)) {
		return "", Manifest{}, fmt.Errorf("%w: database.db is not a SQLite database", ErrInvalidArchive)
	}

	checkDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return "", Manifest{}, fmt.Errorf("%w: cannot open database.db", ErrInvalidArchive)
	}
	checkDB.SetMaxOpenConns(1)
	var quick string
	qerr := checkDB.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&quick)
	_ = checkDB.Close()
	if qerr != nil || quick != "ok" {
		return "", Manifest{}, fmt.Errorf("%w: SQLite quick_check failed", ErrInvalidArchive)
	}

	cleanup = false
	return stageDir, manifest, nil
}

func tableColumns(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, tbl string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `PRAGMA table_info("`+tbl+`")`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var (
			cid        int
			name, ctyp string
			notNull    int
			dflt       sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &ctyp, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

func readTableRows(ctx context.Context, srcDB *sql.DB, tbl string, cols []string) ([][]any, error) {
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = `"` + c + `"`
	}
	rows, err := srcDB.QueryContext(ctx, `SELECT `+strings.Join(quoted, ", ")+` FROM "`+tbl+`"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all [][]any
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		all = append(all, vals)
	}
	return all, rows.Err()
}

func restoreTables(ctx context.Context, liveDB *sql.DB, srcDBPath string, selectedSections []string) (map[string]int, error) {
	srcDB, err := sql.Open("sqlite", srcDBPath)
	if err != nil {
		return nil, err
	}
	defer srcDB.Close()
	srcDB.SetMaxOpenConns(1)

	tx, err := liveDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	restoredCounts := make(map[string]int)
	for _, secID := range selectedSections {
		sec, ok := SectionByID(secID)
		if !ok || len(sec.Tables) == 0 {
			continue
		}
		for _, tbl := range sec.Tables {
			srcCols, err := tableColumns(ctx, srcDB, tbl)
			if err != nil {
				return nil, err
			}
			dstCols, err := tableColumns(ctx, tx, tbl)
			if err != nil {
				return nil, err
			}
			if len(srcCols) == 0 || len(dstCols) == 0 {
				continue
			}
			var common []string
			for _, c := range dstCols {
				if slices.Contains(srcCols, c) {
					common = append(common, c)
				}
			}
			if len(common) == 0 {
				continue
			}
			allRows, err := readTableRows(ctx, srcDB, tbl, common)
			if err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM "`+tbl+`"`); err != nil {
				return nil, err
			}
			if len(allRows) > 0 {
				quoted := make([]string, len(common))
				placeholders := make([]string, len(common))
				for i, c := range common {
					quoted[i] = `"` + c + `"`
					placeholders[i] = "?"
				}
				stmt, err := tx.PrepareContext(ctx, `INSERT INTO "`+tbl+`" (`+strings.Join(quoted, ", ")+`) VALUES (`+strings.Join(placeholders, ", ")+`)`)
				if err != nil {
					return nil, err
				}
				for _, vals := range allRows {
					if _, err := stmt.ExecContext(ctx, vals...); err != nil {
						_ = stmt.Close()
						return nil, err
					}
				}
				if err := stmt.Close(); err != nil {
					return nil, err
				}
			}
			restoredCounts[tbl] = len(allRows)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return restoredCounts, nil
}

func copyDirRecursive(srcDir, dstDir string) error {
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return err
	}
	info, err := os.Stat(srcDir)
	if errors.Is(err, os.ErrNotExist) || err != nil || !info.IsDir() {
		return nil
	}
	return filepath.WalkDir(srcDir, func(full string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, err := filepath.Rel(srcDir, full)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		in, err := os.Open(full)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}

func restoreAssetDir(dataDir, stageDir, assetDir string) error {
	if dataDir == "" || assetDir == "" {
		return nil
	}
	var rb [4]byte
	_, _ = rand.Read(rb[:])
	suffix := hex.EncodeToString(rb[:])

	target := filepath.Join(dataDir, assetDir)
	stagedTarget := filepath.Join(dataDir, "."+assetDir+".new-"+suffix)
	oldBackup := filepath.Join(dataDir, "."+assetDir+".old-"+suffix)
	srcDir := filepath.Join(stageDir, "files", assetDir)

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	if err := copyDirRecursive(srcDir, stagedTarget); err != nil {
		_ = os.RemoveAll(stagedTarget)
		return err
	}
	hadOld := false
	if _, err := os.Stat(target); err == nil {
		if err := os.Rename(target, oldBackup); err != nil {
			_ = os.RemoveAll(stagedTarget)
			return err
		}
		hadOld = true
	}
	if err := os.Rename(stagedTarget, target); err != nil {
		if hadOld {
			_ = os.Rename(oldBackup, target)
		}
		_ = os.RemoveAll(stagedTarget)
		return err
	}
	if hadOld {
		_ = os.RemoveAll(oldBackup)
	}
	return nil
}
