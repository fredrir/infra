package cli

import (
	"testing"

	"github.com/fredrir/infra/internal/dependencies"
	"github.com/fredrir/infra/internal/terminal"
)

func TestUpgradeColorsKeepTheReportedChange(t *testing.T) {
	for _, test := range []struct {
		change dependencies.Change
		want   string
	}{
		{dependencies.Change{Dependency: "tools.uv", From: "1", To: "2"}, "\x1b[36mtools.uv\x1b[0m 1 -> \x1b[32m2\x1b[0m"},
		{dependencies.Change{Dependency: "tools.uv", From: "1", To: "1"}, "\x1b[36mtools.uv\x1b[0m 1 refreshed"},
		{dependencies.Change{Dependency: "tools.uv", From: "1", To: "1", Available: "2", Reason: "broken"}, "\x1b[36mtools.uv\x1b[0m 1 held, \x1b[33m2\x1b[0m available: broken"},
	} {
		if got := colorChange(true, test.change).String(); got != test.want {
			t.Errorf("got %q, want %q", got, test.want)
		}
		if got := colorChange(terminal.Palette(false), test.change); got != test.change {
			t.Errorf("plain change became %q", got)
		}
	}
}
