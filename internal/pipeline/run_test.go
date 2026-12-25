package pipeline

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckWithoutTargetsCoversEverythingAndTheGeneratedBuildFiles(t *testing.T) {
	for _, test := range []struct {
		operation string
		targets   []string
		want      string
	}{
		{"test", nil, " //... //:gazelle_test"},
		{"build", nil, " //..."},
		{"test", []string{"//internal/example:example_test"}, " //internal/example:example_test"},
	} {
		root, bazel, calls := fakeWorkspace(t)
		report, err := Run(context.Background(), Options{Root: root, Local: true, Bazel: bazel, Operation: test.operation, Targets: test.targets, ReportDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		invocation := strings.TrimSpace(readFile(t, calls))
		if !strings.HasPrefix(invocation, test.operation+" ") || !strings.HasSuffix(invocation, test.want) || strings.Count(invocation, "//") != strings.Count(test.want, "//") {
			t.Errorf("%s %v ran %q, want targets%s", test.operation, test.targets, invocation, test.want)
		}
		if got := " " + strings.Join(report.Targets, " "); got != test.want {
			t.Errorf("%s %v reported targets%s, want%s", test.operation, test.targets, got, test.want)
		}
	}
}

func TestConfigurationFailureStillProducesReport(t *testing.T) {
	root := t.TempDir()
	report, err := Run(context.Background(), Options{Root: root, Operation: "test", Local: true})
	if err == nil || report.Success {
		t.Fatal("a run without a toolchain file passed")
	}
	data, err := os.ReadFile(filepath.Join(root, "dist", "reports", "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved Report
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Success || saved.Error == "" || saved.Operation != "test" {
		t.Fatalf("saved report %+v", saved)
	}
}
