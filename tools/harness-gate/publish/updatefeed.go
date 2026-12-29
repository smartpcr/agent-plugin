package publish

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// WriteFeed runs the update-metadata step over the archives of version that dir
// already holds, for the private test-key feed of a guarded run, which has no
// GitHub release (harness:DSH-M5 Stage 3.8). It reads each archive as it is, so an
// archive of signed bytes is listed by the digest of those bytes.
func (u UpdateMetadata) WriteFeed(ctx context.Context, dir, version string) ([]Asset, error) {
	c := &Candidate{Tag: Tag(version), Version: version}
	for _, plat := range PublicTargets {
		name := archiveName(version, plat)
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		c.Assets = append(c.Assets, Asset{Name: name, Path: path, Kind: KindArchive, Platform: plat, SHA256: sum(data)})
	}
	meta, err := u.Write(ctx, dir, c)
	if err != nil {
		return nil, err
	}
	return append(c.Assets, meta...), nil
}

// CopyTampered copies the feed files into dir with every archive altered at the same
// size, so its signed metadata still verifies and only its digest does not match.
func CopyTampered(files []Asset, dir string) error {
	return copyFeed(files, dir, func(a Asset, data []byte) []byte {
		if a.Kind == KindArchive && len(data) > 0 {
			data[len(data)-1] ^= 0xff
		}
		return data
	})
}

// CopyForeign copies the feed files into dir with the metadata signed again by a key
// made here and never kept, so no build trusts it.
func CopyForeign(files []Asset, dir string) error {
	_, foreign, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	signed := map[string]string{UpdateManifestSigFile: UpdateManifestFile, UpdateSumsSigFile: UpdateSumsFile}
	data := map[string][]byte{}
	for _, a := range files {
		if a.Kind == KindUpdateMetadata {
			if data[a.Name], err = os.ReadFile(a.Path); err != nil {
				return err
			}
		}
	}
	return copyFeed(files, dir, func(a Asset, b []byte) []byte {
		if of, ok := signed[a.Name]; ok {
			return detachedSig(foreign, data[of])
		}
		return b
	})
}

func copyFeed(files []Asset, dir string, alter func(Asset, []byte) []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, a := range files {
		data, err := os.ReadFile(a.Path)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, a.Name), alter(a, data), 0o644)
		}
		if err != nil {
			return fmt.Errorf("copying %s: %w", a.Name, err)
		}
	}
	return nil
}
