package media

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var nonSlugRE = regexp.MustCompile(`[^a-z0-9_-]+`)

type AssetStore struct {
	dir string
}

func NewAssetStore(dir string) *AssetStore {
	return &AssetStore{dir: dir}
}

func sanitizeAssetName(raw string) (string, string, error) {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(raw)))
	ext := strings.ToLower(filepath.Ext(base))
	kind := AssetKindForExt(ext)
	if kind == "" {
		return "", "", fmt.Errorf("%w: unsupported extension %q", ErrInvalidAsset, ext)
	}
	stem := strings.TrimSuffix(base, ext)
	stem = strings.Trim(nonSlugRE.ReplaceAllString(stem, "-"), "-_.")
	if stem == "" {
		stem = "asset"
	}
	if len(stem) > 40 {
		stem = stem[:40]
	}
	var rb [3]byte
	_, _ = rand.Read(rb[:])
	name := stem + "-" + hex.EncodeToString(rb[:]) + ext
	if !IsValidAssetName(name) {
		return "", "", ErrInvalidAsset
	}
	return name, kind, nil
}

func (s *AssetStore) List() ([]AssetFile, error) {
	if s.dir == "" {
		return []AssetFile{}, nil
	}
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return []AssetFile{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]AssetFile, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !IsValidAssetName(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		u, k := AssetURLFor(entry.Name())
		if u == "" {
			continue
		}
		out = append(out, AssetFile{
			Name:      entry.Name(),
			URL:       u,
			Kind:      k,
			SizeBytes: info.Size(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *AssetStore) Save(origName string, r io.Reader) (AssetFile, error) {
	if s.dir == "" {
		return AssetFile{}, ErrInvalidAsset
	}
	list, err := s.List()
	if err != nil {
		return AssetFile{}, err
	}
	if len(list) >= MaxAssetFiles {
		return AssetFile{}, fmt.Errorf("%w: asset limit reached (%d)", ErrInvalidAsset, MaxAssetFiles)
	}
	name, kind, err := sanitizeAssetName(origName)
	if err != nil {
		return AssetFile{}, err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return AssetFile{}, err
	}
	tmp, err := os.CreateTemp(s.dir, ".upload-*")
	if err != nil {
		return AssetFile{}, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	n, err := io.Copy(tmp, io.LimitReader(r, MaxAssetBytes+1))
	closeErr := tmp.Close()
	if err != nil || closeErr != nil {
		return AssetFile{}, ErrInvalidAsset
	}
	if n <= 0 {
		return AssetFile{}, fmt.Errorf("%w: empty file", ErrInvalidAsset)
	}
	if n > MaxAssetBytes {
		return AssetFile{}, ErrAssetTooLarge
	}
	finalPath := filepath.Join(s.dir, name)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return AssetFile{}, err
	}
	return AssetFile{
		Name:      name,
		URL:       "/media/assets/" + name,
		Kind:      kind,
		SizeBytes: n,
	}, nil
}

func (s *AssetStore) Open(name string) (*os.File, *os.Root, os.FileInfo, error) {
	if s.dir == "" || !IsValidAssetName(name) {
		return nil, nil, nil, ErrNotFound
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, nil, nil, ErrNotFound
	}
	f, err := root.Open(name)
	if err != nil {
		_ = root.Close()
		return nil, nil, nil, ErrNotFound
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		_ = root.Close()
		return nil, nil, nil, ErrNotFound
	}
	return f, root, info, nil
}

func (s *AssetStore) Delete(name string) error {
	if s.dir == "" || !IsValidAssetName(name) {
		return ErrNotFound
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return ErrNotFound
	}
	defer root.Close()
	if err := root.Remove(name); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	return nil
}
