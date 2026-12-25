package deployment

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeploymentOrderComparesRuns(t *testing.T) {
	deployed := Order{Schema: 1, Image: "ghcr.io/fredrir/example", Revision: strings.Repeat("a", 40), Digest: "sha256:" + strings.Repeat("b", 64), RunID: 20, Attempt: 2}
	for name, test := range map[string]struct {
		run, attempt uint64
		stale        bool
	}{
		"older run":            {19, 100, true},
		"older attempt":        {20, 1, true},
		"same run and attempt": {20, 2, false},
		"newer attempt":        {20, 3, false},
		"newer run":            {21, 1, false},
		"request without run":  {0, 0, false},
	} {
		candidate := deployed
		candidate.RunID, candidate.Attempt = test.run, test.attempt
		if err := checkDeploymentOrder(candidate, deployed); (err != nil) != test.stale {
			t.Errorf("%s: run %d/%d against deployed run 20/2 gave %v", name, test.run, test.attempt, err)
		}
	}
	unordered := deployed
	unordered.RunID, unordered.Attempt = 0, 0
	if err := checkDeploymentOrder(Order{Image: deployed.Image, RunID: 1, Attempt: 1}, unordered); err != nil {
		t.Errorf("run 1/1 against a receipt without a run gave %v", err)
	}
	other := deployed
	other.Image = "ghcr.io/fredrir/other"
	if err := checkDeploymentOrder(other, deployed); err == nil {
		t.Error("a receipt of ghcr.io/fredrir/example was compared with ghcr.io/fredrir/other")
	}
}

func TestReceiptRoundTripsWithAndWithoutRun(t *testing.T) {
	for _, order := range []Order{
		{Schema: 1, Image: "ghcr.io/fredrir/example", Revision: strings.Repeat("a", 40), Digest: "sha256:" + strings.Repeat("b", 64), RunID: 20, Attempt: 2},
		{Schema: 1, Image: "ghcr.io/fredrir/example", Revision: strings.Repeat("a", 40), Digest: "sha256:" + strings.Repeat("b", 64)},
	} {
		data, err := encodeDeploymentOrder(order)
		if err != nil {
			t.Fatal(err)
		}
		if decoded, err := DecodeOrder(data); err != nil || decoded != order {
			t.Fatalf("decoded %+v, %v from %s; want %+v", decoded, err, data, order)
		}
	}
}

func TestDeployRejectsOlderQueuedRunWithoutMutation(t *testing.T) {
	f := newDeployFixture(t, "kustomize", false)
	f.receipt(f.root, Order{Schema: 1, Image: f.options.Image, Revision: f.options.Revision, Digest: f.options.Digest, RunID: 101, Attempt: 1})
	f.commit("Accept newer run")
	f.git("push", "--quiet", "origin", "HEAD:main")
	before := f.deployed()
	if err := f.run(); err == nil || !strings.Contains(err.Error(), "stale deployment") {
		t.Fatalf("expected stale error, got %v", err)
	}
	if f.deployed() != before || f.git("status", "--porcelain") != "" {
		t.Fatal("stale deployment mutated checkout")
	}
}

func TestDeployRejectsNewerRunDuringPushRace(t *testing.T) {
	f := newDeployFixture(t, "kustomize", false)
	other := filepath.Join(t.TempDir(), "other")
	f.git("clone", "--quiet", "--branch", "main", f.remote, other)
	f.receipt(other, Order{Schema: 1, Image: f.options.Image, Revision: f.options.Revision, Digest: f.options.Digest, RunID: 101, Attempt: 1})
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--quiet", "-m", "Accept newer deployment"}, {"push", "--quiet", "origin", "HEAD:main"}} {
		f.git(append([]string{"-C", other}, args...)...)
	}
	before := f.deployed()
	if err := f.run(); err == nil || !strings.Contains(err.Error(), "stale deployment") {
		t.Fatalf("expected stale race rejection, got %v", err)
	}
	if f.deployed() != before {
		t.Fatal("older deployment overwrote newer remote")
	}
}

func TestDeployWithoutRunReplacesReceiptOfNewerRun(t *testing.T) {
	f := newDeployFixture(t, "kustomize", false)
	f.receipt(f.root, Order{Schema: 1, Image: f.options.Image, Revision: strings.Repeat("e", 40), Digest: "sha256:" + strings.Repeat("c", 64), RunID: 101, Attempt: 1})
	f.commit("Deploy run 101")
	f.git("push", "--quiet", "origin", "HEAD:main")
	f.options.RunID, f.options.Attempt = 0, 0
	if err := f.run(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(f.root, deploymentReceiptPath("platform/projects/example", f.options.Image)))
	if err != nil {
		t.Fatal(err)
	}
	want := Order{Schema: 1, Image: f.options.Image, Revision: f.options.Revision, Digest: f.options.Digest}
	if receipt, err := DecodeOrder(data); err != nil || receipt != want {
		t.Fatalf("receipt %+v, %v; want %+v", receipt, err, want)
	}
	if !strings.Contains(f.rendered(""), f.options.Image+"@"+f.options.Digest) {
		t.Fatal("rendered project does not use the requested digest")
	}
}

func TestDeploymentReceiptRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "platform/projects/example"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "platform/projects/example/.deployments")); err != nil {
		t.Fatal(err)
	}
	if err := checkLocalDeploymentOrder(os.DirFS(root), deploymentReceiptPath("platform/projects/example", "ghcr.io/fredrir/example"), Order{}); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestFetchedOrderAllowsUnrelatedRemoteChanges(t *testing.T) {
	f := newDeployFixture(t, "kustomize", false)
	f.git("fetch", "--quiet", "origin", "main")
	if err := checkFetchedDeploymentOrder(context.Background(), f.runner, "platform/projects/example/.deployments/example.json", Order{}); err != nil {
		t.Fatal(err)
	}
}
