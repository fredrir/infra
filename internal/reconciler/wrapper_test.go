package reconciler

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The wrapper is exercised against a local repository with a stand-in for the
// Go toolchain that copies cmd/infra/infra out of the checkout, so the test
// needs only sh and git.
func TestWrapperBuildsMainAndRunsIt(t *testing.T) {
	t.Parallel()
	directory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join("ansible", "roles", "reconciler", "files", "infra-reconcile")
	for {
		if _, err := os.Stat(filepath.Join(directory, script)); err == nil {
			script = filepath.Join(directory, script)
			break
		}
		if filepath.Dir(directory) == directory {
			t.Fatalf("%s is not among the test's files", script)
		}
		directory = filepath.Dir(directory)
	}
	work := t.TempDir()
	origin, cache, builds := filepath.Join(work, "origin"), filepath.Join(work, "cache"), filepath.Join(work, "builds")
	toolchain := filepath.Join(work, "bin")
	if err := os.Mkdir(toolchain, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(toolchain, "go"), []byte(`#!/bin/sh
echo "$*" >>"$BUILDS"
[ ! -e broken ] || exit 1
while [ $# -gt 1 ]; do [ "$1" != -o ] || output=$2; shift; done
cp cmd/infra/infra "$output"
`), 0o755); err != nil {
		t.Fatal(err)
	}
	gitCommand(t, work, "init", "--quiet", "--initial-branch=main", origin)
	commit := func(marker string, broken bool) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(origin, "cmd", "infra"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(origin, "cmd", "infra", "infra"), []byte("#!/bin/sh\necho \""+marker+" $*\"\nexit \"${STATUS:-0}\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if broken {
			if err := os.WriteFile(filepath.Join(origin, "broken"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		gitCommand(t, origin, "add", ".")
		gitCommand(t, origin, "commit", "--quiet", "--no-gpg-sign", "-m", marker)
	}
	run := func(repository string, environment ...string) (string, int) {
		t.Helper()
		command := exec.Command("sh", script, "pending", "--config=apply.json")
		command.Env = append([]string{"PATH=" + toolchain + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + work, "BUILDS=" + builds, "CACHE_DIRECTORY=" + cache, "INFRA_RECONCILE_REPOSITORY=" + repository}, environment...)
		output, err := command.Output()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(output)), command.ProcessState.ExitCode()
	}
	built := func() int {
		data, _ := os.ReadFile(builds)
		return strings.Count(string(data), "\n")
	}
	remote, missing := "file://"+origin, "file://"+filepath.Join(work, "missing")

	if output, code := run(missing); code != 255 || output != "" {
		t.Fatalf("with nothing built and no remote: %q, exit %d", output, code)
	}
	commit("first", false)
	if output, code := run(remote); code != 0 || output != "first reconcile run pending --config=apply.json" || built() != 1 {
		t.Fatalf("first run: %q, exit %d after %d builds", output, code, built())
	}
	if output, code := run(remote, "STATUS=1"); code != 1 || output != "first reconcile run pending --config=apply.json" || built() != 1 {
		t.Fatalf("unchanged main: %q, exit %d after %d builds", output, code, built())
	}
	commit("second", false)
	if output, code := run(remote); code != 0 || !strings.HasPrefix(output, "second ") || built() != 2 {
		t.Fatalf("advanced main: %q, exit %d after %d builds", output, code, built())
	}
	commit("third", true)
	if output, code := run(remote); code != 255 || output != "" || built() != 3 {
		t.Fatalf("main that does not build: %q, exit %d after %d builds", output, code, built())
	}
	if output, code := run(missing); code != 0 || !strings.HasPrefix(output, "second ") || built() != 3 {
		t.Fatalf("unreachable remote: %q, exit %d after %d builds", output, code, built())
	}
	gitCommand(t, origin, "rm", "--quiet", "broken")
	commit("fourth", false)
	if output, code := run(remote); code != 0 || !strings.HasPrefix(output, "fourth ") || built() != 4 {
		t.Fatalf("repaired main: %q, exit %d after %d builds", output, code, built())
	}
}
