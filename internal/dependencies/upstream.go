package dependencies

import (
	"archive/tar"
	"bufio"
	"cmp"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	retries        = 4
	documentLimit  = 256 << 20
	manifestTypes  = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"
	listReferences = "0014command=ls-refs\n00010009peel\n001aref-prefix refs/tags/\n001bref-prefix refs/heads/\n0000"
)

var (
	challenge  = regexp.MustCompile(`([a-z]+)="([^"]*)"`)
	nextPage   = regexp.MustCompile(`<([^>]+)>;\s*rel="?next"?`)
	retryPause = time.Second
)

type upstream struct {
	client    *http.Client
	directory string
	mutex     sync.Mutex
	calls     map[string]*call
}

type call struct {
	once  sync.Once
	value any
	err   error
}

func remember[T any](u *upstream, key string, load func() (T, error)) (T, error) {
	u.mutex.Lock()
	entry, known := u.calls[key]
	if !known {
		entry = &call{}
		u.calls[key] = entry
	}
	u.mutex.Unlock()
	entry.once.Do(func() { entry.value, entry.err = load() })
	value, _ := entry.value.(T)
	return value, entry.err
}

func (u *upstream) request(ctx context.Context, method, address string, header http.Header, body string) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		request, err := http.NewRequestWithContext(ctx, method, address, strings.NewReader(body))
		if err != nil {
			return nil, err
		}
		request.Header = header.Clone()
		response, err := u.client.Do(request)
		if err != nil {
			return nil, err
		}
		if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusUnauthorized {
			return response, nil
		}
		response.Body.Close()
		if attempt == retries || response.StatusCode != http.StatusTooManyRequests && response.StatusCode < http.StatusInternalServerError {
			return nil, fmt.Errorf("%s: %s", address, response.Status)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(retryPause << attempt):
		}
	}
}

func (u *upstream) get(ctx context.Context, address string) (*http.Response, error) {
	response, err := u.request(ctx, http.MethodGet, address, nil, "")
	if err == nil && response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("%s: %s", address, response.Status)
	}
	return response, err
}

func (u *upstream) document(ctx context.Context, address string) ([]byte, error) {
	return remember(u, "document "+address, func() ([]byte, error) {
		response, err := u.get(ctx, address)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(io.LimitReader(response.Body, documentLimit+1))
		if len(body) > documentLimit {
			return nil, fmt.Errorf("%s exceeds %d bytes", address, documentLimit)
		}
		return body, err
	})
}

func (u *upstream) download(ctx context.Context, address string) (string, error) {
	return remember(u, "download "+address, func() (string, error) {
		response, err := u.get(ctx, address)
		if err != nil {
			return "", err
		}
		defer response.Body.Close()
		file, err := os.CreateTemp(u.directory, "download-")
		if err != nil {
			return "", err
		}
		_, err = io.Copy(file, response.Body)
		if err := errors.Join(err, file.Close()); err != nil {
			return "", fmt.Errorf("%s: %w", address, err)
		}
		return file.Name(), nil
	})
}

func digest(reader io.Reader) (string, error) {
	hash := sha256.New()
	_, err := io.Copy(hash, reader)
	return hex.EncodeToString(hash.Sum(nil)), err
}

func (u *upstream) checksum(ctx context.Context, address, member string) (string, error) {
	path, err := u.download(ctx, address)
	if err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if member == "" {
		return digest(file)
	}
	var archive io.Reader
	switch {
	case strings.HasSuffix(address, ".tar.gz"), strings.HasSuffix(address, ".tgz"):
		if archive, err = gzip.NewReader(file); err != nil {
			return "", fmt.Errorf("%s: %w", address, err)
		}
	case strings.HasSuffix(address, ".tar.bz2"):
		archive = bzip2.NewReader(file)
	default:
		return "", fmt.Errorf("%s is not a gzip or bzip2 tar archive", address)
	}
	for entries := tar.NewReader(archive); ; {
		header, err := entries.Next()
		if err != nil {
			return "", fmt.Errorf("%s has no %s: %w", address, member, err)
		}
		if strings.TrimPrefix(header.Name, "./") == member {
			return digest(entries)
		}
	}
}

func registryAddress(image string) string {
	host, repository, _ := strings.Cut(image, "/")
	if host == "docker.io" {
		host = "registry-1.docker.io"
	}
	return "https://" + host + "/v2/" + repository
}

func (u *upstream) registry(ctx context.Context, method, address string) (*http.Response, error) {
	header := http.Header{"Accept": {manifestTypes}}
	response, err := u.request(ctx, method, address, header, "")
	if err != nil || response.StatusCode == http.StatusOK {
		return response, err
	}
	response.Body.Close()
	parameters := map[string]string{}
	for _, match := range challenge.FindAllStringSubmatch(response.Header.Get("WWW-Authenticate"), -1) {
		parameters[match[1]] = match[2]
	}
	token, err := remember(u, "token "+response.Header.Get("WWW-Authenticate"), func() (string, error) {
		query := url.Values{"service": {parameters["service"]}, "scope": {parameters["scope"]}}
		body, err := u.document(ctx, parameters["realm"]+"?"+query.Encode())
		if err != nil {
			return "", err
		}
		var granted struct {
			Token       string `json:"token"`
			AccessToken string `json:"access_token"`
		}
		if err := json.Unmarshal(body, &granted); err != nil || granted.Token+granted.AccessToken == "" {
			return "", fmt.Errorf("%s granted no token", parameters["realm"])
		}
		return cmp.Or(granted.Token, granted.AccessToken), nil
	})
	if err != nil {
		return nil, err
	}
	header.Set("Authorization", "Bearer "+token)
	response, err = u.request(ctx, method, address, header, "")
	if err == nil && response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("%s: %s", address, response.Status)
	}
	return response, err
}

func (u *upstream) tags(ctx context.Context, image string) ([]string, error) {
	return remember(u, "tags "+image, func() ([]string, error) {
		var tags []string
		for address := registryAddress(image) + "/tags/list?n=1000"; address != ""; {
			response, err := u.registry(ctx, http.MethodGet, address)
			if err != nil {
				return nil, err
			}
			var page struct {
				Tags []string `json:"tags"`
			}
			err = json.NewDecoder(io.LimitReader(response.Body, documentLimit)).Decode(&page)
			response.Body.Close()
			if err != nil {
				return nil, fmt.Errorf("%s: %w", address, err)
			}
			tags = append(tags, page.Tags...)
			following := nextPage.FindStringSubmatch(response.Header.Get("Link"))
			if following == nil {
				break
			}
			base, _ := url.Parse(address)
			next, err := base.Parse(following[1])
			if err != nil {
				return nil, fmt.Errorf("%s: %w", address, err)
			}
			address = next.String()
		}
		return tags, nil
	})
}

func (u *upstream) manifest(ctx context.Context, image, tag string) (string, error) {
	return remember(u, "manifest "+image+":"+tag, func() (string, error) {
		address := registryAddress(image) + "/manifests/" + tag
		response, err := u.registry(ctx, http.MethodHead, address)
		if err != nil {
			return "", err
		}
		response.Body.Close()
		pinned := response.Header.Get("Docker-Content-Digest")
		if !digestPattern.MatchString(pinned) {
			return "", fmt.Errorf("%s names no digest", address)
		}
		return pinned, nil
	})
}

type imageManifest struct {
	Manifests []struct {
		Digest   string `json:"digest"`
		Platform struct {
			Architecture string `json:"architecture"`
			OS           string `json:"os"`
		} `json:"platform"`
	} `json:"manifests"`
	Layers []struct {
		Digest string `json:"digest"`
	} `json:"layers"`
}

func (u *upstream) layers(ctx context.Context, image, reference string) (imageManifest, error) {
	address := registryAddress(image) + "/manifests/" + reference
	response, err := u.registry(ctx, http.MethodGet, address)
	if err != nil {
		return imageManifest{}, err
	}
	defer response.Body.Close()
	var manifest imageManifest
	if err := json.NewDecoder(io.LimitReader(response.Body, documentLimit)).Decode(&manifest); err != nil {
		return imageManifest{}, fmt.Errorf("%s: %w", address, err)
	}
	return manifest, nil
}

type layerFile struct{ layer, checksum string }

// layer returns the topmost layer of the linux/amd64 image that holds a file,
// with the checksum of that file.
func (u *upstream) layer(ctx context.Context, image, tag, member string) (layerFile, error) {
	return remember(u, "layer "+image+":"+tag+"#"+member, func() (layerFile, error) {
		manifest, err := u.layers(ctx, image, tag)
		if err != nil {
			return layerFile{}, err
		}
		for _, platform := range manifest.Manifests {
			if platform.Platform.OS == "linux" && platform.Platform.Architecture == "amd64" {
				if manifest, err = u.layers(ctx, image, platform.Digest); err != nil {
					return layerFile{}, err
				}
				break
			}
		}
		for index := len(manifest.Layers) - 1; index >= 0; index-- {
			pinned := manifest.Layers[index].Digest
			address := registryAddress(image) + "/blobs/" + pinned
			response, err := u.registry(ctx, http.MethodGet, address)
			if err != nil {
				return layerFile{}, err
			}
			checksum, err := memberChecksum(response.Body, member)
			response.Body.Close()
			if err != nil {
				return layerFile{}, fmt.Errorf("%s: %w", address, err)
			}
			if checksum != "" {
				return layerFile{strings.TrimPrefix(pinned, "sha256:"), checksum}, nil
			}
		}
		return layerFile{}, fmt.Errorf("%s:%s has no layer with %s for linux/amd64", image, tag, member)
	})
}

func memberChecksum(layer io.Reader, member string) (string, error) {
	archive, err := gzip.NewReader(layer)
	if err != nil {
		return "", err
	}
	for entries := tar.NewReader(archive); ; {
		header, err := entries.Next()
		if err == io.EOF {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if header.Typeflag == tar.TypeReg && strings.TrimPrefix(strings.TrimPrefix(header.Name, "./"), "/") == strings.TrimPrefix(member, "/") {
			return digest(entries)
		}
	}
}

func (u *upstream) references(ctx context.Context, repository string) (map[string]string, error) {
	return remember(u, "references "+repository, func() (map[string]string, error) {
		address := repository + "/git-upload-pack"
		header := http.Header{"Content-Type": {"application/x-git-upload-pack-request"}, "Git-Protocol": {"version=2"}}
		response, err := u.request(ctx, http.MethodPost, address, header, listReferences)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s: %s", address, response.Status)
		}
		references := map[string]string{}
		for packets := bufio.NewReader(io.LimitReader(response.Body, documentLimit)); ; {
			var prefix [4]byte
			if _, err := io.ReadFull(packets, prefix[:]); err != nil {
				return nil, fmt.Errorf("%s: %w", address, err)
			}
			length, err := strconv.ParseUint(string(prefix[:]), 16, 16)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", address, err)
			}
			if length == 0 {
				return references, nil
			}
			if length < 4 {
				continue
			}
			line := make([]byte, length-4)
			if _, err := io.ReadFull(packets, line); err != nil {
				return nil, fmt.Errorf("%s: %w", address, err)
			}
			fields := strings.Fields(string(line))
			if len(fields) < 2 || !commitPattern.MatchString(fields[0]) {
				return nil, fmt.Errorf("%s: unexpected reference %q", address, line)
			}
			references[fields[1]] = fields[0]
			for _, attribute := range fields[2:] {
				if peeled, annotated := strings.CutPrefix(attribute, "peeled:"); annotated {
					references[fields[1]] = peeled
				}
			}
		}
	})
}

func (u *upstream) charts(ctx context.Context, repository, chart string) ([]string, error) {
	index, err := remember(u, "charts "+repository, func() (map[string][]string, error) {
		body, err := u.document(ctx, strings.TrimRight(repository, "/")+"/index.yaml")
		if err != nil {
			return nil, err
		}
		var index struct {
			Entries map[string][]struct {
				Version string `yaml:"version"`
			} `yaml:"entries"`
		}
		if err := yaml.Unmarshal(body, &index); err != nil {
			return nil, fmt.Errorf("%s: %w", repository, err)
		}
		versions := map[string][]string{}
		for name, releases := range index.Entries {
			for _, release := range releases {
				versions[name] = append(versions[name], release.Version)
			}
		}
		return versions, nil
	})
	if err == nil && len(index[chart]) == 0 {
		err = fmt.Errorf("%s has no chart %s", repository, chart)
	}
	return index[chart], err
}

func (u *upstream) providers(ctx context.Context, address string) ([]string, error) {
	body, err := u.document(ctx, address)
	if err != nil {
		return nil, err
	}
	var listing struct {
		Versions []struct {
			Version string `json:"version"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(body, &listing); err != nil {
		return nil, fmt.Errorf("%s: %w", address, err)
	}
	var versions []string
	for _, release := range listing.Versions {
		versions = append(versions, release.Version)
	}
	return versions, nil
}

func (u *upstream) candidates(ctx context.Context, from source, field string) ([]string, error) {
	switch from.kind {
	case chartSource:
		return u.charts(ctx, from.locator, from.selector)
	case providerSource:
		return u.providers(ctx, from.locator)
	case registrySource:
		tags, err := u.tags(ctx, from.locator)
		return extract(capture(from.selector, field, true), from.selector, field, tags...), err
	case gitSource:
		references, err := u.references(ctx, from.locator)
		var tags []string
		for name := range references {
			if tag, tagged := strings.CutPrefix(name, "refs/tags/"); tagged {
				tags = append(tags, tag)
			}
		}
		return extract(capture(from.selector, field, true), from.selector, field, tags...), err
	default:
		body, err := u.document(ctx, from.locator)
		return extract(capture(from.selector, field, false), from.selector, field, string(body)), err
	}
}

func (u *upstream) lookup(ctx context.Context, from source, moved bool) (string, error) {
	switch from.kind {
	case registrySource:
		return u.manifest(ctx, from.locator, from.selector)
	case layerSource, memberSource:
		if !moved {
			return "", nil
		}
		found, err := u.layer(ctx, from.locator, from.selector, from.member)
		if from.kind == layerSource {
			return found.layer, err
		}
		return found.checksum, err
	case gitSource:
		references, err := u.references(ctx, from.locator)
		if err != nil {
			return "", err
		}
		if commit, tagged := references["refs/tags/"+from.selector]; tagged {
			if !moved {
				return "", nil
			}
			return commit, nil
		}
		if commit, branch := references["refs/heads/"+from.selector]; branch {
			return commit, nil
		}
		return "", fmt.Errorf("%s has no %s", from.locator, from.selector)
	case fileSource:
		if !moved {
			return "", nil
		}
		return u.checksum(ctx, from.locator, from.selector)
	}
	return "", fmt.Errorf("%s resolves no value", from)
}
