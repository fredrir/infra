package reconcile

import (
	"testing"

	"github.com/bmatcuk/doublestar/v4"
)

func TestPushIgnoredPathsSelectNothing(t *testing.T) {
	t.Parallel()
	for _, pattern := range pushIgnoredPaths {
		if !doublestar.ValidatePattern(pattern) {
			t.Errorf("invalid pattern %q", pattern)
		}
	}
	for path, ignored := range map[string]bool{"README.md": true, "SECURITY.md": true, "docs/runbook.md": true, "docs/a/b.md": true, "build/evidence/run.json": true, "docs/diagram.svg": false, "platform/README.md": false, "build/evidence/a/run.json": false, "tofu/main.tf": false} {
		if PushIgnored(path) != ignored {
			t.Errorf("%s ignored=%t", path, !ignored)
		}
		if selected := Affected([]string{path}); ignored && (selected.Tofu || selected.Kubernetes || selected.Ansible || selected.Tooling) {
			t.Errorf("push-ignored %s selects %+v", path, selected)
		}
	}
}
