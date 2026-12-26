package reconciler

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
)

func pluginCache(cache, source string) (string, error) {
	lock, err := os.ReadFile(filepath.Join(source, "tofu", ".terraform.lock.hcl"))
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(lock)
	root, current := filepath.Join(cache, "tofu"), hex.EncodeToString(digest[:])
	if err := os.MkdirAll(filepath.Join(root, current), 0o700); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.Name() != current {
			if err := removeTree(filepath.Join(root, entry.Name())); err != nil {
				return "", err
			}
		}
	}
	return filepath.Join(root, current), nil
}
