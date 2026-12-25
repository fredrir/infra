package images_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/fredrir/infra/internal/images"
)

const one, two = "ghcr.io/fredrir/one", "ghcr.io/fredrir/two"

func digest(character string) string { return "sha256:" + strings.Repeat(character, 64) }

// registry answers like the registry does for public images: a token for
// anyone, and for a tag it holds the digest of the manifest in a header.
type registry struct {
	digests map[string]string
	answer  func(w http.ResponseWriter, r *http.Request) bool
}

func (registry *registry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if registry.answer != nil && registry.answer(w, r) {
		return
	}
	if r.URL.Path == "/token" {
		fmt.Fprint(w, `{"token":"registry-token"}`)
		return
	}
	found, ok := registry.digests[r.URL.Path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Docker-Content-Digest", found)
}

func pinner(t *testing.T) (images.Planner, *registry, *bytes.Buffer) {
	t.Helper()
	// The commits made while pinning take nothing from the configuration of
	// whoever runs the tests.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	served := &registry{digests: map[string]string{}}
	p := planner(t, served.ServeHTTP)
	log := &bytes.Buffer{}
	p.Log = log
	return p, served, log
}

// manifest returns where the registry serves an image built from HEAD.
func manifest(t *testing.T, p images.Planner, image string) string {
	t.Helper()
	p.Refresh = true
	for _, entry := range plan(t, p) {
		if entry.Image == image {
			return "/v2/" + strings.TrimPrefix(image, "ghcr.io/") + "/manifests/" + entry.Tag
		}
	}
	t.Fatal("no such image:", image)
	return ""
}

func read(t *testing.T, root, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func output(t *testing.T, root string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = root
	data, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, data)
	}
	return strings.TrimSpace(string(data))
}

func TestPinMovesReferencesToTheDigestBuiltFromHEAD(t *testing.T) {
	p, served, _ := pinner(t)
	files := map[string]string{
		"platform/runner.yaml":        "image: " + one + "@" + digest("a") + "\n",
		"platform/policy.yaml":        `c.image == "` + one + "@" + digest("a") + `" || c.image == "` + two + "@" + digest("b") + "\"\n",
		"platform/app.yaml":           "image: " + two + "@" + digest("b") + "\n",
		"platform/neighbour.yaml":     "image: " + one + "-more@" + digest("a") + "\n",
		"platform/tagged.yaml":        "image: " + one + ":v1\n",
		"platform/pin_test.go":        "package platform\n\nconst image = \"" + one + "@" + digest("a") + "\"\n",
		"platform/testdata/case.yaml": "image: " + one + "@" + digest("a") + "\n",
		"platform/keys.sops.yaml":     "image: " + one + "@" + digest("a") + "\n",
	}
	for path, content := range files {
		write(t, p.Root, path, content)
	}
	commit(t, p.Root)
	write(t, p.Root, "untracked.yaml", "image: "+one+"@"+digest("a")+"\n")
	served.digests[manifest(t, p, one)] = digest("c")
	generated := 0
	generate := func(_ context.Context, root string) ([]string, error) {
		generated++
		if root != p.Root {
			t.Error("generated in", root)
		}
		return []string{"platform/generated.yaml", "platform/policy.yaml"}, nil
	}
	pinned, err := p.Pin(context.Background(), "images/catalog.yaml", generate)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"platform/policy.yaml", "platform/runner.yaml", "platform/generated.yaml"}; !reflect.DeepEqual(pinned.Paths, want) {
		t.Fatalf("paths %v, expected %v", pinned.Paths, want)
	}
	if want := []string{one + "@" + digest("c")}; !reflect.DeepEqual(pinned.References, want) {
		t.Fatalf("references %v, expected %v", pinned.References, want)
	}
	files["platform/runner.yaml"] = "image: " + one + "@" + digest("c") + "\n"
	files["platform/policy.yaml"] = `c.image == "` + one + "@" + digest("c") + `" || c.image == "` + two + "@" + digest("b") + "\"\n"
	files["untracked.yaml"] = "image: " + one + "@" + digest("a") + "\n"
	for path, content := range files {
		if got := read(t, p.Root, path); got != content {
			t.Errorf("%s holds %q, expected %q", path, got, content)
		}
	}
	again, err := p.Pin(context.Background(), "images/catalog.yaml", generate)
	if err != nil || len(again.Paths) != 0 || len(again.References) != 0 || generated != 1 {
		t.Fatalf("a second run wrote %+v, generated %d times, error %v", again, generated, err)
	}
}

func TestPinWithoutReferencesAsksNothing(t *testing.T) {
	p, served, _ := pinner(t)
	served.answer = func(http.ResponseWriter, *http.Request) bool {
		t.Error("the registry was asked")
		return false
	}
	pinned, err := p.Pin(context.Background(), "images/catalog.yaml", nil)
	if err != nil || len(pinned.Paths) != 0 {
		t.Fatalf("wrote %+v, error %v", pinned, err)
	}
}

// A round is what one push sets off: the images whose inputs changed are
// built, the references follow, and the result is committed.
func TestRoundsOfBuildingAndPinningComeToRest(t *testing.T) {
	p, served, _ := pinner(t)
	write(t, p.Root, "images/two/Containerfile", "FROM "+one+"@"+digest("a")+"\n")
	write(t, p.Root, "platform/runner.yaml", "image: "+one+"@"+digest("a")+"\n")
	write(t, p.Root, "platform/app.yaml", "image: "+two+"@"+digest("b")+"\n")
	commit(t, p.Root)
	var rounds []string
	for {
		if len(rounds) > 4 {
			t.Fatalf("still building or pinning: %v", rounds)
		}
		var built []string
		for _, entry := range plan(t, p) {
			served.digests[manifest(t, p, entry.Image)] = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(entry.Tag)))
			built = append(built, strings.TrimPrefix(entry.Image, "ghcr.io/fredrir/"))
		}
		pinned, err := p.Pin(context.Background(), "images/catalog.yaml", nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(built) == 0 && len(pinned.Paths) == 0 {
			break
		}
		rounds = append(rounds, fmt.Sprintf("built %v, wrote %v", built, pinned.Paths))
		if len(pinned.Paths) != 0 {
			commit(t, p.Root)
		}
	}
	want := []string{
		"built [one two], wrote [images/two/Containerfile platform/app.yaml platform/runner.yaml]",
		"built [two], wrote [platform/app.yaml]",
	}
	if !reflect.DeepEqual(rounds, want) {
		t.Fatalf("rounds %q, expected %q", rounds, want)
	}
}

func TestPinLeavesAnImageNamedByItsOwnInputs(t *testing.T) {
	for name, test := range map[string]struct {
		files map[string]string
		kept  []string
	}{
		"input":         {map[string]string{"images/one/base.env": "BASE=" + one + "@" + digest("a") + "\n"}, []string{one}},
		"cli-source":    {map[string]string{"internal/cli/cli.go": "package cli\n\nconst image = \"" + one + "@" + digest("a") + "\"\n"}, []string{one}},
		"shared-input":  {map[string]string{".dockerignore": "# " + two + "@" + digest("a") + "\n"}, []string{two}},
		"another-image": {map[string]string{"images/two/Containerfile": "FROM " + one + "@" + digest("a") + "\n", "pins.lock": two + "@" + digest("a") + "\n"}, []string{one, two}},
		"one-way":       {map[string]string{"images/two/Containerfile": "FROM " + one + "@" + digest("a") + "\n"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			p, served, log := pinner(t)
			test.files["platform/one.yaml"] = "image: " + one + "@" + digest("a") + "\n"
			test.files["platform/two.yaml"] = "image: " + two + "@" + digest("a") + "\n"
			for path, content := range test.files {
				write(t, p.Root, path, content)
			}
			commit(t, p.Root)
			served.digests[manifest(t, p, one)], served.digests[manifest(t, p, two)] = digest("c"), digest("c")
			if _, err := p.Pin(context.Background(), "images/catalog.yaml", nil); err != nil {
				t.Fatal(err)
			}
			for _, image := range []string{one, two} {
				kept := false
				for _, candidate := range test.kept {
					kept = kept || candidate == image
				}
				for path := range test.files {
					if content := read(t, p.Root, path); kept && strings.Contains(content, image+"@"+digest("c")) {
						t.Errorf("%s was moved in %s", image, path)
					} else if !kept && strings.Contains(content, image+"@"+digest("a")) {
						t.Errorf("%s was not moved in %s", image, path)
					}
				}
				if kept != strings.Contains(log.String(), "Left as it is: "+image+",") {
					t.Errorf("log about %s: %s", image, log)
				}
			}
		})
	}
}

func TestPinStopsWhenTheRegistryGivesNoAnswer(t *testing.T) {
	for name, answer := range map[string]func(w http.ResponseWriter, r *http.Request) bool{
		"no-token": func(w http.ResponseWriter, r *http.Request) bool {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		},
		"manifest-error": func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/token" {
				w.WriteHeader(http.StatusInternalServerError)
			}
			return r.URL.Path != "/token"
		},
		"no-digest": func(w http.ResponseWriter, r *http.Request) bool { return r.URL.Path != "/token" },
	} {
		t.Run(name, func(t *testing.T) {
			p, served, _ := pinner(t)
			content := "image: " + one + "@" + digest("a") + "\n"
			write(t, p.Root, "platform/runner.yaml", content)
			commit(t, p.Root)
			served.answer = answer
			pinned, err := p.Pin(context.Background(), "images/catalog.yaml", nil)
			if err == nil || len(pinned.Paths) != 0 || read(t, p.Root, "platform/runner.yaml") != content {
				t.Fatalf("wrote %+v, error %v", pinned, err)
			}
		})
	}
}

func origin(t *testing.T, p images.Planner) string {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "origin.git")
	git(t, p.Root, "init", "--quiet", "--bare", "--initial-branch=main", remote)
	git(t, p.Root, "remote", "add", "origin", remote)
	git(t, p.Root, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	return remote
}

func TestFollowPushesThePinsOfTheNewestMain(t *testing.T) {
	p, served, _ := pinner(t)
	write(t, p.Root, "platform/runner.yaml", "image: "+one+"@"+digest("a")+"\n")
	commit(t, p.Root)
	remote := origin(t, p)
	served.digests[manifest(t, p, one)] = digest("c")
	// Someone else pushes while the first attempt is between writing and pushing.
	other := filepath.Join(t.TempDir(), "other")
	git(t, p.Root, "clone", "--quiet", remote, other)
	attempts := 0
	generate := func(context.Context, string) ([]string, error) {
		if attempts++; attempts == 1 {
			write(t, other, "unrelated", "change\n")
			commit(t, other)
			git(t, other, "push", "--quiet", "origin", "HEAD:main")
		}
		return nil, nil
	}
	pinned, err := p.Follow(context.Background(), "images/catalog.yaml", generate)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"platform/runner.yaml"}; !reflect.DeepEqual(pinned.Paths, want) || attempts != 2 {
		t.Fatalf("paths %v after %d attempts", pinned.Paths, attempts)
	}
	if log := output(t, remote, "log", "--format=%an <%ae> %s", "main"); log != "infra-release <infra-release@users.noreply.github.com> Pin rebuilt images\ntest <test@example.com> change\ntest <test@example.com> change\ntest <test@example.com> change" {
		t.Fatalf("main holds:\n%s", log)
	}
	if body := output(t, remote, "log", "-1", "--format=%b", "main"); body != one+"@"+digest("c") {
		t.Fatalf("commit body %q", body)
	}
	if files := output(t, remote, "show", "--format=", "--name-only", "main"); files != "platform/runner.yaml" {
		t.Fatalf("the commit changed %q", files)
	}
	if content := output(t, remote, "show", "main:platform/runner.yaml"); content != "image: "+one+"@"+digest("c") {
		t.Fatalf("main holds %q", content)
	}
	before := output(t, remote, "rev-parse", "main")
	again, err := p.Follow(context.Background(), "images/catalog.yaml", generate)
	if err != nil || len(again.Paths) != 0 || output(t, remote, "rev-parse", "main") != before {
		t.Fatalf("a second run wrote %+v, error %v", again, err)
	}
}

func TestFollowStartsFromACheckoutWithoutChanges(t *testing.T) {
	p, served, _ := pinner(t)
	write(t, p.Root, "platform/runner.yaml", "image: "+one+"@"+digest("a")+"\n")
	commit(t, p.Root)
	remote := origin(t, p)
	served.digests[manifest(t, p, one)] = digest("c")
	before := output(t, remote, "rev-parse", "main")
	write(t, p.Root, "notes", "mine\n")
	if _, err := p.Follow(context.Background(), "images/catalog.yaml", nil); err == nil {
		t.Fatal("a checkout with changes of its own was moved")
	}
	if output(t, remote, "rev-parse", "main") != before || read(t, p.Root, "notes") != "mine\n" || !strings.Contains(read(t, p.Root, "platform/runner.yaml"), digest("a")) {
		t.Fatal("the refused run changed something")
	}
}

func TestFollowGivesUpWhenThePushIsRefused(t *testing.T) {
	p, served, _ := pinner(t)
	write(t, p.Root, "platform/runner.yaml", "image: "+one+"@"+digest("a")+"\n")
	commit(t, p.Root)
	remote := origin(t, p)
	served.digests[manifest(t, p, one)] = digest("c")
	write(t, remote, "hooks/pre-receive", "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(filepath.Join(remote, "hooks/pre-receive"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := output(t, remote, "rev-parse", "main")
	if _, err := p.Follow(context.Background(), "images/catalog.yaml", nil); err == nil || output(t, remote, "rev-parse", "main") != before {
		t.Fatalf("a refused push was reported as %v", err)
	}
}
