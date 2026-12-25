package repolint

import (
	"context"
	"os/exec"
	"testing"
	"time"
)

func TestCacheWriterCleanupScript(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "python3", "-B", "-m", "unittest", "discover", "-s", ".github/scripts", "-p", "cache_writer_cleanup_test.py")
	command.Dir = root(t)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("cache_writer_cleanup_test.py failed: %v\n%s", err, output)
	}
}
