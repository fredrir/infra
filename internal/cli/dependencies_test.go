package cli_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fredrir/infra/internal/cli"
)

func TestSyncRegeneratesStaleProviderLocks(t *testing.T) {
	lock := func(version string) string {
		return "provider \"registry.opentofu.org/hashicorp/aws\" {\n  version     = \"" + version + "\"\n  hashes = []\n}\n"
	}
	root, tools := t.TempDir(), t.TempDir()
	for path, content := range map[string]string{
		"dependencies.json":        `{"providers": {"hashicorp/aws": {"version": "5.100.0"}}}`,
		"tofu/versions.tf":         "    aws = {\n      source  = \"hashicorp/aws\"\n      version = \"5.99.0\"\n    }\n",
		"tofu/.terraform.lock.hcl": lock("5.99.0"),
	} {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tofu := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$TOFU_CALLS\"\ndirectory=${1#-chdir=}\nif [ \"$2\" = providers ]; then\n  test ! -e \"$directory/.terraform.lock.hcl\" || exit 3\n  test -z \"$TOFU_FAILS\" || exit 1\n  printf '%s' \"$TOFU_LOCK\" > \"$directory/.terraform.lock.hcl\"\nfi\n"
	if err := os.WriteFile(filepath.Join(tools, "tofu"), []byte(tofu), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(tools, "calls")
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TOFU_CALLS", calls)
	t.Setenv("TOFU_LOCK", lock("5.100.0"))
	t.Setenv("TOFU_FAILS", "true")
	var stdout, stderr bytes.Buffer
	if err := cli.Run(context.Background(), []string{"deps", "sync", "--root", root}, &stdout, &stderr); err == nil {
		t.Fatal("failed lock is accepted")
	}
	if content, _ := os.ReadFile(filepath.Join(root, "tofu/.terraform.lock.hcl")); string(content) != lock("5.99.0") {
		t.Fatalf("failed lock left\n%s", content)
	}
	t.Setenv("TOFU_FAILS", "")
	stdout.Reset()
	if err := cli.Run(context.Background(), []string{"deps", "sync", "--root", root}, &stdout, &stderr); err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	if stdout.String() != "tofu/.terraform.lock.hcl\n" {
		t.Errorf("sync changed %q", stdout.String())
	}
	if content, _ := os.ReadFile(filepath.Join(root, "tofu/.terraform.lock.hcl")); string(content) != lock("5.100.0") {
		t.Errorf("lock regenerated as\n%s", content)
	}
	directory := "-chdir=" + filepath.Join(root, "tofu")
	locking := directory + " providers lock -platform=linux_amd64 -platform=linux_arm64 -platform=darwin_amd64 -platform=darwin_arm64"
	recorded, _ := os.ReadFile(calls)
	if want := strings.Join([]string{directory + " get", locking, directory + " get", locking, ""}, "\n"); string(recorded) != want {
		t.Errorf("tofu ran\n%s", recorded)
	}
	if err := cli.Run(context.Background(), []string{"deps", "sync", "--root", root, "--check"}, &stdout, &stderr); err != nil {
		t.Errorf("synchronized repository is rejected: %v", err)
	}
}
