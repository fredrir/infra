package images

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

type Image struct {
	Image        string   `yaml:"image" json:"image"`
	Dockerfile   string   `yaml:"dockerfile" json:"dockerfile"`
	CLI          bool     `yaml:"cli,omitempty" json:"cli,omitempty"`
	Inputs       []string `yaml:"inputs" json:"inputs,omitempty"`
	Check        string   `yaml:"check" json:"check"`
	ScanSkipDirs string   `yaml:"scan-skip-dirs,omitempty" json:"scan-skip-dirs,omitempty"`
	Shell        string   `yaml:"shell,omitempty" json:"shell,omitempty"`
	Tag          string   `yaml:"-" json:"tag,omitempty"`
}

type Planner struct {
	Root     string
	Registry string
	Refresh  bool
	Client   *http.Client
	Log      io.Writer
}

// cliSources decide what the infra binary is. Images that embed it are
// rebuilt when one of these changes; tests and build files are left out.
var cliSources = []string{"cmd/infra", "internal", "go.mod", "go.sum"}

// sharedInputs take part in how every image is built.
var sharedInputs = []string{".github/workflows/images.yml", ".github/workflows/build-image.yml", ".dockerignore"}

var imageName = regexp.MustCompile(`^ghcr\.io/fredrir/[a-z0-9][a-z0-9._/-]*$`)

func (p Planner) Plan(ctx context.Context, catalog string) ([]Image, error) {
	entries, err := p.tagged(ctx, catalog)
	if err != nil {
		return nil, err
	}
	plan := make([]Image, 0, len(entries))
	for _, entry := range entries {
		if !p.Refresh && p.published(ctx, entry) {
			fmt.Fprintln(p.Log, "Unchanged:", entry.Image)
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fmt.Fprintln(p.Log, "Building:", entry.Image)
		entry.Inputs = nil
		plan = append(plan, entry)
	}
	return plan, nil
}

// tagged returns every catalog entry with the tag that names its inputs as
// HEAD holds them.
func (p Planner) tagged(ctx context.Context, catalog string) ([]Image, error) {
	registry, err := url.Parse(p.Registry)
	if err != nil || registry.Host == "" || (registry.Scheme != "https" && registry.Scheme != "http") || registry.User != nil || registry.RawQuery != "" || registry.Fragment != "" {
		return nil, errors.New("registry must be an HTTP(S) URL without credentials, query, or fragment")
	}
	file, err := os.Open(filepath.Join(p.Root, catalog))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var entries []Image
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&entries); err != nil {
		return nil, fmt.Errorf("read catalog: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errors.New("catalog must contain one YAML document")
	}
	seen := make(map[string]bool)
	paths := append([]string(nil), sharedInputs...)
	for _, entry := range entries {
		if !imageName.MatchString(entry.Image) || seen[entry.Image] {
			return nil, fmt.Errorf("invalid or duplicate image: %q", entry.Image)
		}
		seen[entry.Image] = true
		if entry.Dockerfile == "" || entry.Check == "" || len(entry.Inputs) == 0 {
			return nil, fmt.Errorf("%s requires dockerfile, check, and inputs", entry.Image)
		}
		for _, path := range entry.Inputs {
			if !filepath.IsLocal(path) || strings.ContainsAny(path, "\r\n") {
				return nil, fmt.Errorf("%s has invalid input path %q", entry.Image, path)
			}
		}
		paths = append(paths, entry.Inputs...)
	}
	objects, err := p.objects(ctx, paths)
	if err != nil {
		return nil, err
	}
	cli := ""
	var shared strings.Builder
	for _, path := range sharedInputs {
		fmt.Fprintln(&shared, objects[path])
	}
	for index, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, err := json.Marshal(entry)
		if err != nil {
			return nil, err
		}
		hash := sha256.New()
		fmt.Fprintf(hash, "%s\n%s\n", data, shared.String())
		for _, path := range entry.Inputs {
			fmt.Fprintln(hash, objects[path])
		}
		if entry.CLI {
			if cli == "" {
				if cli, err = p.cliSourceDigest(ctx); err != nil {
					return nil, err
				}
			}
			fmt.Fprintln(hash, "infra", cli)
		}
		entries[index].Tag = fmt.Sprintf("inputs-%x", hash.Sum(nil))
	}
	return entries, nil
}

// feeds reports whether a change to a path gives the image another tag.
func (entry Image) feeds(path string) bool {
	within := func(base string) bool { return path == base || strings.HasPrefix(path, base+"/") }
	if slices.Contains(sharedInputs, path) || slices.ContainsFunc(entry.Inputs, within) {
		return true
	}
	return entry.CLI && slices.ContainsFunc(cliSources, within) && cliSource(path)
}

func cliSource(path string) bool {
	return !strings.HasSuffix(path, "_test.go") && !strings.HasSuffix(path, "/BUILD.bazel") && !strings.Contains(path, "/testdata/")
}

func (p Planner) objects(ctx context.Context, paths []string) (map[string]string, error) {
	var input strings.Builder
	for _, path := range paths {
		fmt.Fprintln(&input, "HEAD:"+path)
	}
	command := exec.CommandContext(ctx, "git", "cat-file", "--batch-check=%(objectname)")
	command.Dir = p.Root
	command.Stdin = strings.NewReader(input.String())
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("read Git build inputs: %w", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	if len(lines) != len(paths) {
		return nil, errors.New("Git returned an incomplete set of build inputs")
	}
	objects := make(map[string]string, len(paths))
	for index, object := range lines {
		if strings.Contains(object, " ") || object == "" {
			return nil, fmt.Errorf("build input is missing from HEAD: %s", paths[index])
		}
		objects[paths[index]] = object
	}
	return objects, nil
}

func (p Planner) cliSourceDigest(ctx context.Context) (string, error) {
	command := exec.CommandContext(ctx, "git", append([]string{"ls-tree", "-r", "HEAD", "--"}, cliSources...)...)
	command.Dir = p.Root
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("read CLI sources: %w", err)
	}
	hash := sha256.New()
	found := false
	for _, line := range strings.Split(strings.TrimSuffix(string(output), "\n"), "\n") {
		_, path, ok := strings.Cut(line, "\t")
		if !ok || !cliSource(path) {
			continue
		}
		found = true
		fmt.Fprintln(hash, line)
	}
	if !found {
		return "", errors.New("HEAD has no CLI sources for the images that embed the CLI")
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func (p Planner) published(ctx context.Context, entry Image) bool {
	status, _, err := p.manifest(ctx, entry)
	return err == nil && status == http.StatusOK
}

// manifest asks the registry for the manifest behind an image's tag, without
// credentials, and returns the response status and the digest it names.
func (p Planner) manifest(ctx context.Context, entry Image) (int, string, error) {
	name := strings.TrimPrefix(entry.Image, "ghcr.io/")
	registry := strings.TrimRight(p.Registry, "/")
	query := url.Values{"service": {"ghcr.io"}, "scope": {"repository:" + name + ":pull"}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, registry+"/token?"+query.Encode(), nil)
	if err != nil {
		return 0, "", err
	}
	response, err := p.Client.Do(request)
	if err != nil {
		return 0, "", err
	}
	var token struct {
		Token string `json:"token"`
	}
	err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&token)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || err != nil || token.Token == "" {
		return 0, "", fmt.Errorf("registry gave no token for %s: %s", name, response.Status)
	}
	request, err = http.NewRequestWithContext(ctx, http.MethodHead, registry+"/v2/"+name+"/manifests/"+entry.Tag, nil)
	if err != nil {
		return 0, "", err
	}
	request.Header.Set("Authorization", "Bearer "+token.Token)
	request.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json")
	response, err = p.Client.Do(request)
	if err != nil {
		return 0, "", err
	}
	response.Body.Close()
	return response.StatusCode, response.Header.Get("Docker-Content-Digest"), nil
}
