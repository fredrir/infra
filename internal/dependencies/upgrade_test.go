package dependencies

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

var (
	fourth = "sha256:" + strings.Repeat("d", 64)
	fifth  = "sha256:" + strings.Repeat("e", 64)
	commit = strings.Repeat("1", 40)
)

type fake struct {
	mutex     sync.Mutex
	images    map[string]map[string]string
	manifests map[string]string
	blobs     map[string]string
	refs      map[string][]string
	files     map[string]string
	refusals  map[string]int
}

func (f *fake) RoundTrip(request *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	f.serve(recorder, request)
	return recorder.Result(), nil
}

func (f *fake) serve(response http.ResponseWriter, request *http.Request) {
	address := request.URL.Host + request.URL.Path
	f.mutex.Lock()
	refused := f.refusals[address] > 0
	if refused {
		f.refusals[address]--
	}
	f.mutex.Unlock()
	host, path, registry := strings.Cut(address, "/v2/")
	image, listing := strings.CutSuffix(path, "/tags/list")
	switch {
	case refused:
		response.WriteHeader(http.StatusTooManyRequests)
	case registry && request.Header.Get("Authorization") != "Bearer granted":
		response.Header().Set("WWW-Authenticate", `Bearer realm="https://auth.example.test/token",service="registry",scope="repository:`+image+`:pull"`)
		response.WriteHeader(http.StatusUnauthorized)
	case registry && listing:
		tags := slices.Sorted(maps.Keys(f.images[host+"/"+image]))
		tags = tags[slices.Index(tags, request.URL.Query().Get("last"))+1:]
		if len(tags) > 2 {
			tags = tags[:2]
			response.Header().Set("Link", "</v2/"+image+"/tags/list?last="+tags[1]+`>; rel="next"`)
		}
		fmt.Fprintf(response, `{"tags": ["%s"]}`, strings.Join(tags, `", "`))
	case registry && strings.Contains(path, "/blobs/"):
		_, pinned, _ := strings.Cut(path, "/blobs/")
		body, published := f.blobs[pinned]
		if !published {
			http.NotFound(response, request)
			return
		}
		io.WriteString(response, body)
	case registry:
		image, tag, _ := strings.Cut(path, "/manifests/")
		pinned, published := f.images[host+"/"+image][tag]
		if body, stored := f.manifests[tag]; stored {
			pinned, published = tag, true
			defer io.WriteString(response, body)
		} else if published {
			defer io.WriteString(response, f.manifests[pinned])
		}
		if !published {
			http.NotFound(response, request)
			return
		}
		response.Header().Set("Docker-Content-Digest", pinned)
	case strings.HasSuffix(address, "/git-upload-pack") && request.Header.Get("Git-Protocol") == "version=2":
		for _, reference := range f.refs[strings.TrimSuffix(address, "/git-upload-pack")] {
			fmt.Fprintf(response, "%04x%s\n", len(reference)+5, reference)
		}
		io.WriteString(response, "0000")
	default:
		body, published := f.files[address]
		if !published {
			http.NotFound(response, request)
			return
		}
		io.WriteString(response, body)
	}
}

func upgraded(t *testing.T, root string, from *fake, options UpgradeOptions) ([]string, error) {
	t.Helper()
	options.Client = &http.Client{Transport: from}
	changes, err := Upgrade(context.Background(), root, options)
	var lines []string
	for _, change := range changes {
		lines = append(lines, change.String())
	}
	return lines, err
}

func checksum(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func archive(t *testing.T, members map[string]string) string {
	t.Helper()
	var buffer bytes.Buffer
	compressed := gzip.NewWriter(&buffer)
	writer := tar.NewWriter(compressed)
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if err := writer.WriteHeader(&tar.Header{Name: "./" + name, Mode: 0o755, Size: int64(len(members[name]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(members[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.String()
}

func TestUpgradeMovesEveryEntryToItsNewestRelease(t *testing.T) {
	tagged, branch := strings.Repeat("2", 40), strings.Repeat("3", 40)
	bundle := archive(t, map[string]string{"README": "text", "runsc": "runtime"})
	lock := "provider \"registry.opentofu.org/hashicorp/aws\" {\n  version     = \"5.99.0\"\n  hashes = []\n}\n"
	template := `{
  "toolchain": {
    "go": {
      "version": "<go>",
      "bookworm": "<bookworm>",
      "sources": {
        "version": "oci://docker.io/library/golang:{version}-bookworm",
        "bookworm": "oci://docker.io/library/golang:{version}-bookworm"
      },
      "pins": {
        "go.mod": ["\ngo {version}\n"],
        "images/app/Containerfile": ["golang:{version}-bookworm@{bookworm}"]
      }
    }
  },
  "hosts": {
    "gvisor": {
      "version": "<gvisor>",
      "sha256": "<bundle>",
      "runsc_sha256": "<runsc>",
      "sources": {
        "version": "git+https://github.com/google/gvisor#release-{version}",
        "sha256": "https://github.com/google/gvisor/releases/download/release-{version}/gvisor.tar.gz",
        "runsc_sha256": "https://github.com/google/gvisor/releases/download/release-{version}/gvisor.tar.gz#runsc"
      },
      "pins": {"runtime.yml": ["release-{version}", "bundle: {sha256}", "runsc: {runsc_sha256}"]}
    },
    "guest": {
      "version": "<guest>",
      "sha256": "<disk>",
      "sources": {
        "version": "https://images.example.test/noble/#href=\"{version}/\"",
        "sha256": "https://images.example.test/noble/{version}/SHA256SUMS#{sha256} *noble.img"
      },
      "pins": {"runtime.yml": ["noble/{version}/noble.img", "disk: {sha256}"]}
    }
  },
  "tools": {
    "yq": {
      "version": "<yq>",
      "url": "https://github.com/mikefarah/yq/releases/download/v{version}/yq_linux_amd64",
      "sha256": "<binary>",
      "binaries": {"yq": ""}
    }
  },
  "images": {
    "alpine": {"name": "docker.io/library/alpine", "version": "<alpine>", "digest": "<base>"},
    "debian": {"name": "public.ecr.aws/docker/library/debian", "version": "12", "digest": "<floating>"}
  },
  "charts": {
    "loki": {"repository": "https://charts.example.test/helm/", "version": "<loki>"},
    "runner": {"repository": "oci://ghcr.io/actions/charts", "version": "<runner>"}
  },
  "actions": {
    "actions/cache": {"version": "<cache>", "revision": "<tagged>"},
    "actions/checkout": {"version": "v7.0.1", "revision": "` + commit + `"},
    "octo-sts/action": {"version": "main", "revision": "<branch>"}
  },
  "providers": {
    "hashicorp/aws": {"version": "<aws>"}
  }
}
`
	before := strings.NewReplacer("<go>", "1.27.3", "<bookworm>", first, "<gvisor>", "20260907.0", "<bundle>", first[7:], "<runsc>", second[7:],
		"<guest>", "20260911", "<disk>", third[7:], "<yq>", "4.53.6", "<binary>", first[7:], "<alpine>", "3.24.4", "<base>", first, "<floating>", second,
		"<loki>", "18.13.0", "<runner>", "0.14.2", "<cache>", "v6.1.0", "<tagged>", commit, "<branch>", commit, "<aws>", "5.99.0").Replace(template)
	after := strings.NewReplacer("<go>", "1.27.5", "<bookworm>", fourth, "<gvisor>", "20261224.0", "<bundle>", checksum(bundle), "<runsc>", checksum("runtime"),
		"<guest>", "20261215", "<disk>", fourth[7:], "<yq>", "4.55.1", "<binary>", checksum("yq"), "<alpine>", "3.25.1", "<base>", fifth, "<floating>", fourth,
		"<loki>", "18.17.1", "<runner>", "0.15.1", "<cache>", "v6.2.0", "<tagged>", tagged, "<branch>", branch, "<aws>", "5.100.0").Replace(template)
	root := repository(t, map[string]string{
		File:                         before,
		"go.mod":                     "module example\n\ngo 1.27.3\n",
		"images/app/Containerfile":   "FROM golang:1.27.3-bookworm@" + first + "\nFROM docker.io/library/alpine:3.24.4@" + first + "\nFROM public.ecr.aws/docker/library/debian:12@" + second + "\n",
		"runtime.yml":                "gvisor: release-20260907.0\nbundle: " + first[7:] + "\nrunsc: " + second[7:] + "\nurl: noble/20260911/noble.img\ndisk: " + third[7:] + "\n",
		"platform/loki.yaml":         "  chart:\n    spec:\n      chart: loki\n      version: 18.13.0\n",
		"platform/runner.yaml":       "  chart:\n    spec:\n      chart: runner\n      version: 0.14.2\n",
		".github/workflows/test.yml": "      - uses: actions/cache@" + commit + "\n      - uses: actions/checkout@" + commit + "\n      - uses: octo-sts/action@" + commit + "\n",
		"tofu/versions.tf":           "    aws = {\n      source  = \"hashicorp/aws\"\n      version = \"5.99.0\"\n    }\n",
		"tofu/.terraform.lock.hcl":   lock,
	})
	from := &fake{
		images: map[string]map[string]string{
			"registry-1.docker.io/library/golang":  {"1.27.3-bookworm": first, "1.27.5-bookworm": fourth, "1.27.5-alpine": third, "1.28rc1-bookworm": third, "2.0.0-bookworm": third},
			"registry-1.docker.io/library/alpine":  {"3.24.4": first, "3.25": third, "3.25.1": fifth, "4.0.0": third, "20260127": third, "edge": third},
			"public.ecr.aws/docker/library/debian": {"12": fourth, "13": third},
			"ghcr.io/actions/charts/runner":        {"0.14.2": first, "0.15.1": first, "1.0.0": first},
		},
		refs: map[string][]string{
			"github.com/google/gvisor":    {commit + " refs/tags/release-20260907.0", commit + " refs/tags/release-20261224.0", commit + " refs/tags/release-20270101.0-rc"},
			"github.com/mikefarah/yq":     {commit + " refs/tags/v4.53.6", commit + " refs/tags/v4.55.1", commit + " refs/tags/v4.56.0-beta", commit + " refs/tags/3.4.1"},
			"github.com/actions/cache":    {commit + " refs/tags/v6.1.0", strings.Repeat("9", 40) + " refs/tags/v6.2.0 peeled:" + tagged, commit + " refs/tags/v7.0.0", commit + " refs/heads/main"},
			"github.com/actions/checkout": {branch + " refs/tags/v7.0.1"},
			"github.com/octo-sts/action":  {branch + " refs/heads/main", commit + " refs/tags/v1.1.1"},
		},
		files: map[string]string{
			"auth.example.test/token": `{"token": "granted"}`,
			"github.com/google/gvisor/releases/download/release-20261224.0/gvisor.tar.gz": bundle,
			"images.example.test/noble/":                                       `<a href="20260911/">20260911/</a> <a href="20261215/">20261215/</a> <a href="current/">current/</a>`,
			"images.example.test/noble/20261215/SHA256SUMS":                    fifth[7:] + " *noble-arm64.img\n" + fourth[7:] + " *noble.img\n",
			"github.com/mikefarah/yq/releases/download/v4.55.1/yq_linux_amd64": "yq",
			"charts.example.test/helm/index.yaml":                              "entries:\n  loki:\n  - version: 18.13.0\n  - version: 18.17.1\n  - version: 18.18.0-rc.1\n  - version: 19.0.0\n  tempo:\n  - version: 18.99.0\n",
			"registry.opentofu.org/v1/providers/hashicorp/aws/versions":        `{"versions": [{"version": "5.99.0"}, {"version": "5.100.0"}, {"version": "6.0.0"}]}`,
		},
	}
	lines, err := upgraded(t, root, from, UpgradeOptions{Options: Options{LockProviders: func(_ context.Context, directory string) error {
		return os.WriteFile(filepath.Join(directory, ".terraform.lock.hcl"), []byte(strings.Replace(lock, "5.99.0", "5.100.0", 1)), 0o644)
	}}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"toolchain.go 1.27.3 -> 1.27.5", "hosts.guest 20260911 -> 20261215", "hosts.gvisor 20260907.0 -> 20261224.0", "tools.yq 4.53.6 -> 4.55.1",
		"images.alpine 3.24.4 -> 3.25.1", "images.debian 12 refreshed", "charts.loki 18.13.0 -> 18.17.1", "charts.runner 0.14.2 -> 0.15.1",
		"actions.actions/cache v6.1.0 -> v6.2.0", "actions.octo-sts/action main refreshed", "providers.hashicorp/aws 5.99.0 -> 5.100.0",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("upgrade reported\n%s", strings.Join(lines, "\n"))
	}
	if got := content(t, root, File); got != after {
		t.Errorf("catalog rewritten as\n%s", got)
	}
	if err := Check(root); err != nil {
		t.Errorf("upgraded repository is rejected: %v", err)
	}
	for path, want := range map[string]string{
		"go.mod":                     "module example\n\ngo 1.27.5\n",
		"images/app/Containerfile":   "FROM golang:1.27.5-bookworm@" + fourth + "\nFROM docker.io/library/alpine:3.25.1@" + fifth + "\nFROM public.ecr.aws/docker/library/debian:12@" + fourth + "\n",
		"runtime.yml":                "gvisor: release-20261224.0\nbundle: " + checksum(bundle) + "\nrunsc: " + checksum("runtime") + "\nurl: noble/20261215/noble.img\ndisk: " + fourth[7:] + "\n",
		"platform/loki.yaml":         "  chart:\n    spec:\n      chart: loki\n      version: 18.17.1\n",
		".github/workflows/test.yml": "      - uses: actions/cache@" + tagged + "\n      - uses: actions/checkout@" + commit + "\n      - uses: octo-sts/action@" + branch + "\n",
		"tofu/versions.tf":           "    aws = {\n      source  = \"hashicorp/aws\"\n      version = \"5.100.0\"\n    }\n",
	} {
		if got := content(t, root, path); got != want {
			t.Errorf("%s rendered\n%s", path, got)
		}
	}
	from.files["github.com/mikefarah/yq/releases/download/v4.55.1/yq_linux_amd64"] = "replaced"
	if lines, err := upgraded(t, root, from, UpgradeOptions{}); err != nil || len(lines) != 0 {
		t.Errorf("second upgrade reported %v: %v", lines, err)
	}
}

func TestUpgradeMovesOnlyWhatIsSelected(t *testing.T) {
	catalog := func(caddy, image, alpine, base string) string {
		return `{"toolchain": {"caddy": {"version": "` + caddy + `", "image": "` + image + `",
			"sources": {"version": "oci://docker.io/library/caddy:{version}-alpine", "image": "oci://docker.io/library/caddy:{version}-alpine"},
			"pins": {"images/caddy/Containerfile": ["caddy:{version}-alpine@{image}"]}}},
			"images": {"alpine": {"name": "docker.io/library/alpine", "version": "` + alpine + `", "digest": "` + base + `"}}}`
	}
	root := repository(t, map[string]string{
		File:                         catalog("2.11.4", first, "3.24.4", first),
		"images/caddy/Containerfile": "FROM caddy:2.11.4-alpine@" + first + "\nFROM docker.io/library/alpine:3.24.4@" + first + "\n",
	})
	from := &fake{
		images: map[string]map[string]string{
			"registry-1.docker.io/library/caddy":  {"2.11.4-alpine": first, "2.11.9-alpine": fifth, "2.11.9": third},
			"registry-1.docker.io/library/alpine": {"3.24.4": first, "3.25.1": fourth},
		},
		files: map[string]string{"auth.example.test/token": `{"access_token": "granted"}`},
	}
	moved := []string{"toolchain.caddy 2.11.4 -> 2.11.9", "images.alpine 3.24.4 -> 3.25.1"}
	if lines, err := upgraded(t, root, from, UpgradeOptions{DryRun: true}); err != nil || !slices.Equal(lines, moved) || content(t, root, File) != catalog("2.11.4", first, "3.24.4", first) {
		t.Fatalf("dry run reported %v and wrote\n%s\n%v", lines, content(t, root, File), err)
	}
	if _, err := upgraded(t, root, from, UpgradeOptions{Only: []string{"toolchain.caddy", "charts", "toolchain.absent"}}); err == nil || err.Error() != "dependencies.json has no charts, toolchain.absent" {
		t.Errorf("unknown selection: %v", err)
	}
	lines, err := upgraded(t, root, from, UpgradeOptions{Only: []string{"toolchain.caddy"}})
	if err != nil || !slices.Equal(lines, moved[:1]) || content(t, root, File) != catalog("2.11.9", fifth, "3.24.4", first) {
		t.Fatalf("named upgrade reported %v and wrote\n%s\n%v", lines, content(t, root, File), err)
	}
	if got, want := content(t, root, "images/caddy/Containerfile"), "FROM caddy:2.11.9-alpine@"+fifth+"\nFROM docker.io/library/alpine:3.24.4@"+first+"\n"; got != want {
		t.Errorf("Containerfile rendered\n%s", got)
	}
	if lines, err := upgraded(t, root, from, UpgradeOptions{Only: []string{"images"}}); err != nil || !slices.Equal(lines, moved[1:]) || content(t, root, File) != catalog("2.11.9", fifth, "3.25.1", fourth) {
		t.Fatalf("section upgrade reported %v and wrote\n%s\n%v", lines, content(t, root, File), err)
	}
}

func TestUpgradeMovesModuleRequirements(t *testing.T) {
	root := repository(t, map[string]string{
		File: `{"toolchain": {"dagger": {"version": "0.21.9", "engine": "` + first + `",
			"sources": {"version": "oci://registry.dagger.io/engine:v{version}", "engine": "oci://registry.dagger.io/engine:v{version}"},
			"pins": {"engine.yml": ["engine:v{version}@{engine}"]}, "modules": {"go.mod": "dagger.io/dagger@v{version}"}}}}`,
		"engine.yml": "image: registry.dagger.io/engine:v0.21.9@" + first + "\n",
		"go.mod":     "require dagger.io/dagger v0.21.9\n",
	})
	from := &fake{
		images: map[string]map[string]string{"registry.dagger.io/engine": {"v0.21.9": first, "v0.21.12": fourth}},
		files:  map[string]string{"auth.example.test/token": `{"token": "granted"}`},
	}
	lines, err := upgraded(t, root, from, UpgradeOptions{Options: Options{RequireModule: func(_ context.Context, directory, module, version string) error {
		return os.WriteFile(filepath.Join(directory, "go.mod"), []byte("require "+module+" "+version+"\n"), 0o644)
	}}})
	if err != nil || !slices.Equal(lines, []string{"toolchain.dagger 0.21.9 -> 0.21.12"}) {
		t.Fatalf("upgrade reported %v: %v", lines, err)
	}
	if got, want := content(t, root, "engine.yml"), "image: registry.dagger.io/engine:v0.21.12@"+fourth+"\n"; got != want {
		t.Errorf("engine.yml rendered\n%s", got)
	}
	if got, want := content(t, root, "go.mod"), "require dagger.io/dagger v0.21.12\n"; got != want {
		t.Errorf("go.mod rendered\n%s", got)
	}
	if err := Check(root); err != nil {
		t.Errorf("upgraded repository is rejected: %v", err)
	}
}

func TestEditedEntriesHaveTheirValuesLookedUp(t *testing.T) {
	layer := archive(t, map[string]string{"gatus": "monitor", "etc/passwd": "users"})
	index, manifest := "sha256:"+checksum("index"), "sha256:"+checksum("manifest")
	catalog := func(yq, binary, alpine, base, gatus, archived, monitor, cache string) string {
		return `{
  "hosts": {
    "gatus": {
      "version": "` + gatus + `",
      "archive_sha256": "` + archived + `",
      "binary_sha256": "` + monitor + `",
      "sources": {
        "version": "oci://docker.io/twinproduction/gatus:v{version}",
        "archive_sha256": "oci+layer://docker.io/twinproduction/gatus:v{version}#gatus",
        "binary_sha256": "oci+file://docker.io/twinproduction/gatus:v{version}#gatus"
      },
      "pins": {"gatus.yml": ["archive: {archive_sha256}", "binary: {binary_sha256}"]}
    }
  },
  "tools": {
    "yq": {"version": "` + yq + `", "url": "https://github.com/mikefarah/yq/releases/download/v{version}/yq_linux_amd64", "sha256": "` + binary + `", "binaries": {"yq": ""}}
  },
  "images": {
    "alpine": {"name": "docker.io/library/alpine", "version": "` + alpine + `", "digest": "` + base + `"}
  },
  "actions": {
    "actions/cache": {"version": "v6.1.0", "revision": "` + cache + `"}
  }
}
`
	}
	committed := catalog("4.53.6", first[7:], "3.24.4", first, "5.36.0", second[7:], third[7:], commit)
	root := repository(t, map[string]string{
		File:                         catalog("4.55.1", first[7:], "3.25.1", first, "5.38.0", second[7:], third[7:], strings.Repeat("4", 40)),
		"images/app/Containerfile":   "FROM docker.io/library/alpine:3.24.4@" + first + "\n",
		"gatus.yml":                  "archive: " + second[7:] + "\nbinary: " + third[7:] + "\n",
		".github/workflows/test.yml": "      - uses: actions/cache@" + commit + "\n",
	})
	from := &fake{
		images: map[string]map[string]string{
			"registry-1.docker.io/library/alpine":       {"3.24.4": first, "3.25.1": fifth},
			"registry-1.docker.io/twinproduction/gatus": {"v5.38.0": index},
		},
		manifests: map[string]string{
			index:    `{"manifests": [{"digest": "sha256:` + checksum("arm") + `", "platform": {"os": "linux", "architecture": "arm64"}}, {"digest": "` + manifest + `", "platform": {"os": "linux", "architecture": "amd64"}}]}`,
			manifest: `{"layers": [{"digest": "sha256:` + checksum(layer) + `"}, {"digest": "sha256:` + checksum("config") + `"}]}`,
		},
		blobs: map[string]string{"sha256:" + checksum(layer): layer, "sha256:" + checksum("config"): archive(t, map[string]string{"config/config.yaml": "endpoints"})},
		files: map[string]string{
			"auth.example.test/token": `{"token": "granted"}`,
			"github.com/mikefarah/yq/releases/download/v4.55.1/yq_linux_amd64": "yq",
		},
	}
	var resolved []string
	options := Options{Previous: []byte(committed), Client: &http.Client{Transport: from}, Resolved: func(change Change) { resolved = append(resolved, change.String()) }}
	changed, err := Sync(context.Background(), root, options)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"hosts.gatus 5.38.0 refreshed", "tools.yq 4.55.1 refreshed", "images.alpine 3.25.1 refreshed"}; !slices.Equal(resolved, want) {
		t.Errorf("synchronization looked up %q", resolved)
	}
	if want := []string{".github/workflows/test.yml", File, "gatus.yml", "images/app/Containerfile", ToolAssets}; !slices.Equal(changed, want) {
		t.Errorf("synchronization changed %q", changed)
	}
	if got, want := content(t, root, File), catalog("4.55.1", checksum("yq"), "3.25.1", fifth, "5.38.0", checksum(layer), checksum("monitor"), strings.Repeat("4", 40)); got != want {
		t.Errorf("catalog rewritten as\n%s", got)
	}
	if got, want := content(t, root, "gatus.yml"), "archive: "+checksum(layer)+"\nbinary: "+checksum("monitor")+"\n"; got != want {
		t.Errorf("gatus.yml rendered\n%s", got)
	}
	resolved = nil
	options.Previous = []byte(content(t, root, File))
	if changed, err := Sync(context.Background(), root, options); err != nil || len(changed)+len(resolved) != 0 {
		t.Errorf("second synchronization changed %q and looked up %q: %v", changed, resolved, err)
	}
}

func TestRejectedUpgradesWriteNothing(t *testing.T) {
	catalog := `{"images": {"alpine": {"name": "docker.io/library/alpine", "version": "3.24.4", "digest": "` + first + `", "pins": {"absent.yml": ["tag: {version}"]}}}}`
	root := repository(t, map[string]string{File: catalog})
	from := &fake{
		images: map[string]map[string]string{"registry-1.docker.io/library/alpine": {"3.24.4": first, "3.24.5": fourth}},
		files:  map[string]string{"auth.example.test/token": `{"token": "granted"}`},
	}
	lines, err := upgraded(t, root, from, UpgradeOptions{})
	if len(lines) != 0 || err == nil || !strings.Contains(err.Error(), "the upgraded dependencies.json is rejected: images.alpine: ") || content(t, root, File) != catalog {
		t.Errorf("rejected upgrade reported %v and wrote\n%s\n%v", lines, content(t, root, File), err)
	}
}

func TestNewestReleaseKeepsItsShapeAndMajor(t *testing.T) {
	even := `[0-9]+\.[0-9]*[02468]\..*`
	for name, test := range map[string]struct {
		current, allow string
		major          bool
		candidates     []string
		want           string
	}{
		"numeric order":       {current: "v1.9.0", candidates: []string{"v1.9.5", "v1.10.0", "v1.10.0-rc.1", "1.11.0"}, want: "v1.10.0"},
		"never older":         {current: "1.2.3", candidates: []string{"1.2.2", "1.1.9"}, want: "1.2.3"},
		"major held":          {current: "3.24.4", candidates: []string{"3.24.10", "3.9.9", "4.0.0", "edge", "20260127"}, want: "3.24.10"},
		"major crossed":       {current: "3.24.4", major: true, candidates: []string{"3.24.10", "4.0.0"}, want: "4.0.0"},
		"floating tag":        {current: "17-bookworm", candidates: []string{"17.10-bookworm", "18-bookworm", "17-trixie"}, want: "17-bookworm"},
		"floating tag raised": {current: "17-bookworm", major: true, candidates: []string{"17.10-bookworm", "18-bookworm"}, want: "18-bookworm"},
		"variant":             {current: "17.10-alpine3.24", candidates: []string{"17.9-alpine3.25", "17.12-alpine3.24", "17.12-alpine3.25", "18.1-alpine3.25"}, want: "17.12-alpine3.25"},
		"calendar":            {current: "2026.9.1", candidates: []string{"2026.12.2", "2027.1.0"}, want: "2027.1.0"},
		"dated build":         {current: "20260911", candidates: []string{"20261215", "20260101"}, want: "20261215"},
		"stable line":         {current: "1.30.5", allow: even, candidates: []string{"1.30.9", "1.31.11", "1.32.0"}, want: "1.32.0"},
		"fixed release":       {current: "22.04", allow: `22\.04`, major: true, candidates: []string{"22.10", "24.04"}, want: "22.04"},
		"unversioned":         {current: "server", candidates: []string{"server-cuda", "full"}, want: "server"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := latest(test.candidates, test.current, test.allow, test.major); got != test.want {
				t.Errorf("newest of %v after %s is %s", test.candidates, test.current, got)
			}
		})
	}
}

func TestFailedEntriesLeaveTheOthersApplied(t *testing.T) {
	pause := retryPause
	retryPause = 0
	t.Cleanup(func() { retryPause = pause })
	tool := func(name, version, sum string) string {
		return `"` + name + `": {"version": "` + version + `", "url": "https://github.com/example/` + name + `/releases/download/v{version}/` + name + `", "sha256": "` + sum + `", "binaries": {"` + name + `": ""}}`
	}
	gatus := `"hosts": {"gatus": {"version": "5.36.0", "layer_sha256": "` + third[7:] + `", "sources": {"version": "oci://docker.io/twinproduction/gatus:v{version}"}}}`
	root := repository(t, map[string]string{File: `{` + gatus + `, "tools": {` + tool("age", "1.3.2", first[7:]) + `, ` + tool("yq", "4.53.6", second[7:]) + `}}`})
	from := &fake{
		images: map[string]map[string]string{"registry-1.docker.io/twinproduction/gatus": {"v5.36.0": first, "v5.38.0": fourth}},
		refs: map[string][]string{
			"github.com/example/age": {commit + " refs/tags/v1.3.2", commit + " refs/tags/v1.4.0"},
			"github.com/example/yq":  {commit + " refs/tags/v4.53.6", commit + " refs/tags/v4.55.1"},
		},
		files:    map[string]string{"auth.example.test/token": `{"token": "granted"}`, "github.com/example/age/releases/download/v1.4.0/age": "age"},
		refusals: map[string]int{"github.com/example/age/git-upload-pack": 2, "github.com/example/age/releases/download/v1.4.0/age": 1},
	}
	lines, err := upgraded(t, root, from, UpgradeOptions{Only: []string{"tools", "hosts.gatus"}})
	if !slices.Equal(lines, []string{"tools.age 1.3.2 -> 1.4.0"}) {
		t.Errorf("upgrade reported %v", lines)
	}
	for _, problem := range []string{"hosts.gatus: no source for layer_sha256", "tools.yq: https://github.com/example/yq/releases/download/v4.55.1/yq: 404 Not Found"} {
		if err == nil || !strings.Contains(err.Error(), problem) {
			t.Errorf("failure %q does not report %q", err, problem)
		}
	}
	if got, want := content(t, root, File), `{`+gatus+`, "tools": {`+tool("age", "1.4.0", checksum("age"))+`, `+tool("yq", "4.53.6", second[7:])+`}}`; got != want {
		t.Errorf("catalog rewritten as\n%s", got)
	}
	from.refusals["github.com/example/age/git-upload-pack"] = retries + 1
	if _, err := upgraded(t, root, from, UpgradeOptions{Only: []string{"tools.age"}}); err == nil || !strings.Contains(err.Error(), "429 Too Many Requests") {
		t.Errorf("refused upstream: %v", err)
	}
}

func TestCatalogRejectsUnusableSources(t *testing.T) {
	entry := func(members string) string { return `{"toolchain": {"go": {"version": "1.27.3", ` + members + `}}}` }
	for name, test := range map[string]struct{ catalog, problem string }{
		"unknown scheme":     {entry(`"sources": {"version": "ftp://example.test/{version}"}`), `is not oci://, oci\+layer://, oci\+file://, git\+https:// or https://`},
		"untagged image":     {entry(`"sources": {"version": "oci://docker.io/library/golang"}`), `names no tag`},
		"unnamed ref":        {entry(`"sources": {"version": "git+https://github.com/golang/go"}`), `names no ref`},
		"undeclared field":   {entry(`"sources": {"sha256": "https://example.test/go{version}.tar.gz"}`), `source for undeclared sha256`},
		"undeclared value":   {entry(`"sources": {"version": "oci://docker.io/library/golang:{release}"}`), `refers to undeclared release`},
		"composed version":   {`{"toolchain": {"go": {"version": "{upstream}-infra.1", "upstream": "1.27.3", "sources": {"version": "oci://docker.io/library/golang:{version}"}}}}`, `searches for version, which is composed of other fields`},
		"circular checksum":  {entry(`"sha256": "` + first[7:] + `", "sources": {"sha256": "https://example.test/{sha256}"}`), `source for sha256 locates itself`},
		"chained checksums":  {entry(`"sha256": "` + first[7:] + `", "digest": "` + first + `", "sources": {"sha256": "https://example.test/go", "digest": "oci://example.test/go:{sha256}"}`), `source for digest depends on sha256, which is not a version`},
		"invalid allow":      {entry(`"allow": "("`), `invalid allow "\("`},
		"layer without file": {entry(`"sha256": "` + first[7:] + `", "sources": {"sha256": "oci+layer://docker.io/library/golang:{version}"}`), `names a file only for oci\+layer and oci\+file`},
	} {
		t.Run(name, func(t *testing.T) {
			rejected(t, repository(t, map[string]string{File: test.catalog}), test.problem)
		})
	}
}
