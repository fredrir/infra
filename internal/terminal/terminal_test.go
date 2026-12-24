package terminal_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fredrir/infra/internal/terminal"
)

func TestColorFollowsTheEnvironmentAndNeverReachesFiles(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "output"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, test := range []struct {
		none, force string
		want        terminal.Palette
	}{
		{},
		{force: "1", want: true},
		{force: "0"},
		{none: "1", force: "1"},
	} {
		t.Setenv("NO_COLOR", test.none)
		t.Setenv("FORCE_COLOR", test.force)
		if got := terminal.For(file); got != test.want {
			t.Errorf("NO_COLOR=%q FORCE_COLOR=%q colors a file: %t", test.none, test.force, got)
		}
	}
}

func TestStepColorsOnlyItsLabel(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	for force, want := range map[string]string{"": "Built: infra 2\n", "1": "\x1b[32mBuilt:\x1b[0m infra 2\n"} {
		t.Setenv("FORCE_COLOR", force)
		var output strings.Builder
		if terminal.Step(&output, "Built:", "infra", 2); output.String() != want {
			t.Errorf("FORCE_COLOR=%q prints %q, want %q", force, output.String(), want)
		}
	}
}
