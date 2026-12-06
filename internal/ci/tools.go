package ci

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"golang.org/x/sync/errgroup"
)

const toolDownloadTimeout = 15 * time.Minute

type ToolAsset struct{ URL, Digest, Member string }

func NewToolClient() *http.Client { return &http.Client{Timeout: toolDownloadTimeout} }

func Tool(name string) (ToolAsset, bool) {
	asset, ok := ToolAssets[name]
	return asset, ok
}

func InstallTools(ctx context.Context, temporary, pathOutput string, names []string) error {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return fmt.Errorf("tool assets require linux/amd64")
	}
	if temporary == "" {
		return fmt.Errorf("runner temporary directory is required")
	}
	for _, name := range names {
		if _, ok := ToolAssets[name]; !ok {
			return fmt.Errorf("unknown tool %q", name)
		}
	}
	directory := filepath.Join(temporary, "tools")
	if cache := os.Getenv("INFRA_TOOL_CACHE"); cache != "" {
		directory = cache
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	downloads := os.Getenv("INFRA_TOOL_DOWNLOADS")
	if downloads != "" {
		if err := pruneToolDownloads(downloads); err != nil {
			return err
		}
	}
	client := NewToolClient()
	group, installContext := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for _, name := range names {
		asset := ToolAssets[name]
		group.Go(func() error {
			if err := InstallTool(installContext, client, asset, filepath.Join(directory, name), downloads); err != nil {
				return fmt.Errorf("install %s: %w", name, err)
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	if pathOutput != "" {
		file, err := os.OpenFile(pathOutput, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(file, directory)
		closeErr := file.Close()
		if err != nil {
			return err
		}
		return closeErr
	}
	return nil
}

func pruneToolDownloads(directory string) error {
	pinned := map[string]bool{}
	for _, asset := range ToolAssets {
		pinned[asset.Digest] = true
	}
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !pinned[entry.Name()] {
			if err := os.RemoveAll(filepath.Join(directory, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func InstallTool(ctx context.Context, client *http.Client, asset ToolAsset, destination, downloads string) error {
	if cachedToolMatches(destination, asset.Digest) {
		return nil
	}
	work, err := os.MkdirTemp(filepath.Dir(destination), ".tool-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	download, err := downloadToolAsset(ctx, client, asset, cmp.Or(downloads, work))
	if err != nil {
		return err
	}
	path := filepath.Join(work, "binary")
	if asset.Member == "" {
		err = copyToolBinary(download, path)
	} else {
		err = extractToolBinary(download, asset.Member, path)
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0755); err != nil {
		return err
	}
	if err := os.Rename(path, destination); err != nil {
		return err
	}
	binaryDigest, err := toolDigest(destination)
	if err != nil {
		return err
	}
	metadata, err := json.Marshal(toolReceipt{Asset: asset.Digest, Binary: binaryDigest})
	if err != nil {
		return err
	}
	receipt := filepath.Join(work, "receipt")
	if err := os.WriteFile(receipt, metadata, 0600); err != nil {
		return err
	}
	return os.Rename(receipt, destination+".json")
}

func downloadToolAsset(ctx context.Context, client *http.Client, asset ToolAsset, directory string) (string, error) {
	path := filepath.Join(directory, asset.Digest)
	if digest, err := fileDigest(path); err == nil && digest == asset.Digest {
		return path, nil
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return "", err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("tool server returned HTTP %d", response.StatusCode)
	}
	download, err := os.CreateTemp(directory, ".download-")
	if err != nil {
		return "", err
	}
	defer os.Remove(download.Name())
	digest := sha256.New()
	_, err = io.Copy(&limitedWriter{Writer: io.MultiWriter(download, digest), remaining: 512 << 20}, response.Body)
	closeErr := download.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if hex.EncodeToString(digest.Sum(nil)) != asset.Digest {
		return "", fmt.Errorf("tool checksum mismatch")
	}
	return path, os.Rename(download.Name(), path)
}

func fileDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func copyToolBinary(source, destination string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(output, input)
	return errors.Join(err, output.Close())
}

func extractToolBinary(source, member, destination string) error {
	file, err := os.Open(source)
	if err != nil {
		return err
	}
	defer file.Close()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer compressed.Close()
	archive := tar.NewReader(compressed)
	found := false
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if header.Name != member && header.Name != "./"+member {
			continue
		}
		if found || header.Typeflag != tar.TypeReg || header.Size < 0 || header.Size > 512<<20 {
			return fmt.Errorf("invalid tool archive member")
		}
		found = true
		output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
		if err != nil {
			return err
		}
		_, err = io.Copy(output, archive)
		if err = errors.Join(err, output.Close()); err != nil {
			return err
		}
	}
	if !found {
		return fmt.Errorf("tool archive has no %s", member)
	}
	return nil
}

type toolReceipt struct{ Asset, Binary string }

func toolDigest(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return "", fmt.Errorf("tool must be executable regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func cachedToolMatches(path, asset string) bool {
	data, err := os.ReadFile(path + ".json")
	if err != nil {
		return false
	}
	var receipt toolReceipt
	if json.Unmarshal(data, &receipt) != nil || receipt.Asset != asset {
		return false
	}
	digest, err := toolDigest(path)
	return err == nil && digest == receipt.Binary
}
