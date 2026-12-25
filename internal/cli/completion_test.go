package cli_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fredrir/infra/internal/cli"
)

func TestCompletionFollowsUsageAndRepository(t *testing.T) {
	root := t.TempDir()
	for path, content := range map[string]string{
		"dependencies.json":                       `{"providers": {"hashicorp/aws": {"version": "5.100.0"}}}`,
		"dev/bench/scenarios.yaml":                "- {name: render, command: render, runs: 1}\n- {name: validate, command: validate, runs: 1}\n",
		"ansible/k3s.yml":                         "[]\n",
		"platform/projects/y/kustomization.yaml":  "resources: []\n",
		"platform/projects/kustomization.yaml":    "resources: []\n",
		"platform/projects/unfinished/notes.yaml": "",
	} {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const failed, files, none, directories = ":1", ":0", ":4", ":16"
	for _, test := range []struct {
		command string
		want    []string
	}{
		{"ci postgres", []string{"start", "stop", none}},
		{"ci postgres start", []string{none}},
		{"packages index --key=key", []string{"apt", "rpm", "apk", none}},
		{"packages index --key=key apt", []string{directories}},
		{"dev bench compare", []string{files}},
		{"dev bench compare base candidate", []string{none}},
		{"dev qualify kata", []string{files}},
		{"dev hosts play --root=" + root, []string{"k3s.yml", none}},
		{"dev bench run --root=" + root, []string{"render", "validate", none}},
		{"dev bench run render --root=" + root, []string{"validate", none}},
		{"dev bench run --root=" + filepath.Join(root, "ansible"), []string{failed}},
		{"dev render --root=" + root + " --project", []string{"y", none}},
		{"upgrade --root=" + root, []string{"providers", "providers.hashicorp/aws\t5.100.0", none}},
		{"reconcile verify --scope", []string{"cloud", "full", none}},
		{"dev engine start --profile", []string{"build", "kata", none}},
		{"dev setup --timeout", []string{none}},
		{"dev setup --root", []string{directories}},
		{"doctor", []string{none}},
	} {
		var output bytes.Buffer
		if err := cli.Run(context.Background(), append(append([]string{"__complete"}, strings.Fields(test.command)...), ""), &output, io.Discard); err != nil {
			t.Errorf("%s: %v", test.command, err)
		}
		if want := strings.Join(test.want, "\n") + "\n"; output.String() != want {
			t.Errorf("%s completes to %q, want %q", test.command, output.String(), want)
		}
	}
}

func TestCompletionPrintsAZshScript(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("FORCE_COLOR", "1")
	var output bytes.Buffer
	if err := cli.Run(context.Background(), []string{"completion", "zsh"}, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(output.String(), "#compdef infra\n") || strings.Contains(output.String(), "\x1b") {
		t.Errorf("unexpected script:\n%s", &output)
	}
}

func TestHelpColorsHeadingsCommandsAndFlags(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	help := map[string]string{}
	for _, force := range []string{"", "1"} {
		t.Setenv("FORCE_COLOR", force)
		var output bytes.Buffer
		if err := cli.Run(context.Background(), []string{"dev", "--help"}, &output, io.Discard); err != nil {
			t.Fatal(err)
		}
		help[force] = output.String()
	}
	for _, want := range []string{"\x1b[1mUsage:\x1b[0m\n  infra dev [flags]\n", "\n  \x1b[36mbench\x1b[0m       Benchmark", "\n  \x1b[36m-h, --help\x1b[0m", "\x1b[36m--root\x1b[0m string ", "Repository directory \x1b[2m(default \".\")\x1b[0m\n"} {
		if !strings.Contains(help["1"], want) {
			t.Errorf("colored help lacks %q:\n%s", want, help["1"])
		}
	}
	plain := strings.NewReplacer("\x1b[0m", "", "\x1b[1m", "", "\x1b[2m", "", "\x1b[36m", "").Replace(help["1"])
	if strings.Contains(help[""], "\x1b") || plain != help[""] {
		t.Errorf("color changes the text:\n%s", help[""])
	}
}
