package dependencies

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	first  = "sha256:" + strings.Repeat("a", 64)
	second = "sha256:" + strings.Repeat("b", 64)
	third  = "sha256:" + strings.Repeat("c", 64)
)

func repository(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for path, content := range files {
		target := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func synchronized(t *testing.T, root string) []string {
	t.Helper()
	changed, err := Sync(context.Background(), root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(root); err != nil {
		t.Fatalf("synchronized repository is rejected: %v", err)
	}
	return changed
}

func content(t *testing.T, root, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func rejected(t *testing.T, root string, problems ...string) {
	t.Helper()
	err := Check(root)
	if err == nil {
		t.Fatal("repository is accepted")
	}
	for _, problem := range problems {
		if !regexp.MustCompile(problem).MatchString(err.Error()) {
			t.Errorf("rejection %q does not report %q", err, problem)
		}
	}
}

func TestPinsFollowTheCatalog(t *testing.T) {
	root := repository(t, map[string]string{
		File: `{"hosts": {"k3s": {"version": "1.36.4", "sha256": "` + first[7:] + `", "url": "https://example.test/v{version}/k3s", "hold": "fixture", "pins": {
			"defaults.yml": ["k3s_version: v{version}+k3s1", "file: k3s\n  sha256: {sha256}", "source: {url}"]}}}}`,
		"defaults.yml": "k3s_version: v1.36.3+k3s1\nk3s_artifacts:\n  file: k3s\n  sha256: " + second[7:] + "\nother_sha256: " + third[7:] + "\nsource: https://example.test/v1.36.3/k3s\n",
	})
	rejected(t, root, `defaults\.yml differs from dependencies\.json`)
	if changed := synchronized(t, root); !slices.Equal(changed, []string{"defaults.yml"}) {
		t.Errorf("synchronization changed %v", changed)
	}
	want := "k3s_version: v1.36.4+k3s1\nk3s_artifacts:\n  file: k3s\n  sha256: " + first[7:] + "\nother_sha256: " + third[7:] + "\nsource: https://example.test/v1.36.4/k3s\n"
	if got := content(t, root, "defaults.yml"); got != want {
		t.Errorf("pins rendered\n%s", got)
	}
	if changed := synchronized(t, root); len(changed) != 0 {
		t.Errorf("second synchronization changed %v", changed)
	}
}

func TestPinsAndExpectationsRequireTheirConsumers(t *testing.T) {
	root := repository(t, map[string]string{
		File: `{"toolchain": {"dagger": {"version": "0.21.9",
			"pins": {"engine.yml": ["engine:v{version}"], "absent.yml": ["v{version}"], "literal.yml": ["no field"]},
			"expects": {"go.mod": ["dagger.io/dagger v{version}\n"]}}}}`,
		"engine.yml":  "image: runner:v0.21.9\n",
		"literal.yml": "no field\n",
		"go.mod":      "require dagger.io/dagger v0.21.8\n",
	})
	rejected(t, root, `toolchain\.dagger: engine\.yml has no "engine:v\{version\}"`, `absent\.yml`, `names no field`, `go\.mod has no "dagger\.io/dagger v0\.21\.9\\n"`)
}

func TestImagesFollowTheCatalog(t *testing.T) {
	root := repository(t, map[string]string{
		File: `{"images": {
			"alpine": {"name": "docker.io/library/alpine", "version": "3.24.3", "digest": "` + first + `"},
			"postgres": {"name": "docker.io/library/postgres", "untagged": true, "version": "17.10-alpine3.24", "digest": "` + second + `"},
			"postgres-bookworm": {"name": "docker.io/library/postgres", "version": "17-bookworm", "digest": "` + third + `"},
			"loki": {"name": "docker.io/grafana/loki", "version": "3.7.7", "digest": "` + first + `", "pins": {"platform/loki.yaml": ["tag: {version}@{digest}", "sha: {hex}"]}}}}`,
		"images/web/Containerfile":      "FROM alpine:3.23@" + third + " AS base\nFROM docker.io/library/alpine@" + second + "\n",
		"platform/database.yaml":        "image: docker.io/library/postgres@" + first + "\n",
		"build/projects/app/checks":     "FROM docker.io/library/postgres:16-bookworm@" + first + "\nFROM ghcr.io/fredrir/app@" + third + "\n",
		"platform/loki.yaml":            "tag: 3.7.6@" + third + "\nsha: " + third[7:] + "\n",
		"internal/app/fixture_test.go":  "docker.io/library/unknown:1@" + first,
		"platform/secret.sops.yaml":     "docker.io/library/unknown:1@" + first,
		"internal/app/testdata/fixture": "docker.io/library/unknown:1@" + first,
	})
	synchronized(t, root)
	for path, want := range map[string]string{
		"images/web/Containerfile":  "FROM alpine:3.24.3@" + first + " AS base\nFROM docker.io/library/alpine:3.24.3@" + first + "\n",
		"platform/database.yaml":    "image: docker.io/library/postgres@" + second + "\n",
		"build/projects/app/checks": "FROM docker.io/library/postgres:17-bookworm@" + third + "\nFROM ghcr.io/fredrir/app@" + third + "\n",
		"platform/loki.yaml":        "tag: 3.7.7@" + first + "\nsha: " + first[7:] + "\n",
	} {
		if got := content(t, root, path); got != want {
			t.Errorf("%s rendered\n%s", path, got)
		}
	}
}

func TestReferencesMustBeDeclaredAndUsed(t *testing.T) {
	root := repository(t, map[string]string{
		File: `{"images": {"alpine": {"name": "docker.io/library/alpine", "version": "3.24.3", "digest": "` + first + `"},
			"node": {"name": "docker.io/library/node", "version": "26.10.0-trixie", "digest": "` + first + `"},
			"node-slim": {"name": "docker.io/library/node", "version": "26.8.2-trixie-slim", "digest": "` + second + `"}},
			"actions": {"actions/cache": {"version": "v6.1.0", "revision": "` + strings.Repeat("1", 40) + `"}},
			"charts": {"loki": {"repository": "https://example.test/charts", "version": "18.13.0"}},
			"providers": {"hashicorp/aws": {"version": "5.100.0"}}}`,
		"platform/app.yaml":          "image: docker.io/library/nginx:1.30@" + first + "\nimage: docker.io/library/node:26-alpine@" + first + "\n",
		"platform/release.yaml":      "  chart:\n    spec:\n      chart: tempo\n      version: 3.0.0\n",
		".github/workflows/test.yml": "      - uses: actions/checkout@" + strings.Repeat("2", 40) + "\n      - uses: ./.github/actions/local\n",
		"tofu/versions.tf":           "    hcloud = {\n      source  = \"hetznercloud/hcloud\"\n      version = \"1.69.0\"\n    }\n",
	})
	rejected(t, root,
		`platform/app\.yaml: image docker\.io/library/nginx is not in dependencies\.json`,
		`image docker\.io/library/node:26-alpine matches 0 of node, node-slim`,
		`chart tempo is not in dependencies\.json`,
		`action actions/checkout is not in dependencies\.json`,
		`provider hetznercloud/hcloud is not in dependencies\.json`,
		`images\.alpine is not used`, `actions\.actions/cache is not used`, `charts\.loki is not used`, `providers\.hashicorp/aws is not used`)
}

func TestActionsChartsAndProvidersFollowTheCatalog(t *testing.T) {
	revision := strings.Repeat("1", 40)
	lock := "provider \"registry.opentofu.org/hashicorp/aws\" {\n  version     = \"5.99.0\"\n  hashes = []\n}\n"
	root := repository(t, map[string]string{
		File: `{"actions": {"actions/cache": {"version": "v6.1.0", "revision": "` + revision + `"}},
			"charts": {"loki": {"repository": "https://example.test/charts", "version": "18.13.0"}},
			"providers": {"hashicorp/aws": {"version": "5.100.0"}}}`,
		".github/workflows/test.yml":          "      - uses: actions/cache/restore@" + strings.Repeat("2", 40) + "\n      - uses: actions/cache@" + strings.Repeat("3", 40) + "\n",
		"platform/loki.yaml":                  "  chart:\n    spec:\n      chart: loki\n      version: 18.12.0\n      sourceRef:\n        kind: HelmRepository\n",
		"tofu/versions.tf":                    "    aws = {\n      source  = \"hashicorp/aws\"\n      version = \"5.99.0\"\n    }\n",
		"tofu/.terraform.lock.hcl":            lock,
		"tofu/modules/dns/versions.tf":        "    aws = {\n      source = \"hashicorp/aws\"\n      version = \"5.98.0\"\n    }\n",
		"tofu/reconciler/versions.tf":         "    aws = {\n      source  = \"hashicorp/aws\"\n      version = \"5.100.0\"\n    }\n",
		"tofu/reconciler/.terraform.lock.hcl": strings.Replace(lock, "5.99.0", "5.100.0", 1),
	})
	rejected(t, root, `tofu/\.terraform\.lock\.hcl differs from dependencies\.json`, `tofu/versions\.tf differs`)
	if _, err := Sync(context.Background(), root, Options{}); err == nil || !strings.Contains(err.Error(), "tofu/.terraform.lock.hcl is stale") {
		t.Errorf("stale lock without a locker: %v", err)
	}
	var locked []string
	changed, err := Sync(context.Background(), root, Options{LockProviders: func(_ context.Context, directory string) error {
		locked = append(locked, directory)
		return os.WriteFile(filepath.Join(directory, ".terraform.lock.hcl"), []byte(strings.Replace(lock, "5.99.0", "5.100.0", 1)), 0o644)
	}})
	if err != nil || !slices.Equal(locked, []string{filepath.Join(root, "tofu")}) || !slices.Contains(changed, "tofu/.terraform.lock.hcl") {
		t.Fatalf("locked %v, changed %v: %v", locked, changed, err)
	}
	if err := Check(root); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		".github/workflows/test.yml":   "      - uses: actions/cache/restore@" + revision + "\n      - uses: actions/cache@" + revision + "\n",
		"platform/loki.yaml":           "  chart:\n    spec:\n      chart: loki\n      version: 18.13.0\n      sourceRef:\n        kind: HelmRepository\n",
		"tofu/versions.tf":             "    aws = {\n      source  = \"hashicorp/aws\"\n      version = \"5.100.0\"\n    }\n",
		"tofu/modules/dns/versions.tf": "    aws = {\n      source = \"hashicorp/aws\"\n      version = \"5.100.0\"\n    }\n",
	} {
		if got := content(t, root, path); got != want {
			t.Errorf("%s rendered\n%s", path, got)
		}
	}
}

func TestToolsAreGeneratedFromTheCatalog(t *testing.T) {
	root := repository(t, map[string]string{
		File: `{"tools": {
			"yq": {"version": "4.53.6", "url": "https://example.test/v{version}/yq_linux_amd64", "sha256": "` + first[7:] + `", "hold": "fixture", "binaries": {"yq": ""}},
			"age": {"version": "1.3.2", "url": "https://example.test/age-v{version}.tar.gz", "sha256": "` + second[7:] + `", "hold": "fixture", "binaries": {"age": "age-{version}/age", "age-keygen": "age-{version}/age-keygen"}}}}`,
	})
	if changed := synchronized(t, root); !slices.Equal(changed, []string{ToolAssets}) {
		t.Fatalf("synchronization changed %v", changed)
	}
	want := `package ci

var ToolAssets = map[string]ToolAsset{
	"age":        {URL: "https://example.test/age-v1.3.2.tar.gz", Digest: "` + second[7:] + `", Member: "age-1.3.2/age"},
	"age-keygen": {URL: "https://example.test/age-v1.3.2.tar.gz", Digest: "` + second[7:] + `", Member: "age-1.3.2/age-keygen"},
	"yq":         {URL: "https://example.test/v4.53.6/yq_linux_amd64", Digest: "` + first[7:] + `", Member: ""},
}
`
	if got := content(t, root, ToolAssets); got != want {
		t.Errorf("tool table rendered\n%s", got)
	}
}

func TestCatalogRejectsIncompleteEntries(t *testing.T) {
	for name, test := range map[string]struct{ catalog, problem string }{
		"unknown section":    {`{"modules": {}}`, `unknown section "modules"`},
		"no version":         {`{"toolchain": {"go": {}}}`, `toolchain\.go: no version`},
		"unpinned image":     {`{"images": {"alpine": {"name": "docker.io/library/alpine", "version": "3.24.3", "digest": "latest"}}}`, `images\.alpine: invalid digest`},
		"short image name":   {`{"images": {"alpine": {"name": "alpine", "version": "3.24.3", "digest": "` + first + `"}}}`, `images\.alpine: invalid name`},
		"abbreviated action": {`{"actions": {"actions/cache": {"version": "v6.1.0", "revision": "55cc834"}}}`, `invalid revision`},
		"tool without url":   {`{"tools": {"yq": {"version": "4.53.6", "sha256": "` + first[7:] + `", "binaries": {"yq": ""}}}}`, `tools\.yq: no url`},
		"escaping pin":       {`{"toolchain": {"go": {"version": "1.27.3", "pins": {"../go.mod": ["go {version}"]}}}}`, `not a repository path`},
		"self reference":     {`{"toolchain": {"go": {"version": "{version}"}}}`, `version refers to itself`},
		"shared binary": {`{"tools": {"a": {"version": "1", "url": "https://example.test/a", "sha256": "` + first[7:] + `", "binaries": {"x": ""}},
			"b": {"version": "1", "url": "https://example.test/b", "sha256": "` + first[7:] + `", "binaries": {"x": ""}}}}`, `binary x is declared twice`},
	} {
		t.Run(name, func(t *testing.T) {
			rejected(t, repository(t, map[string]string{File: test.catalog}), test.problem)
		})
	}
}
