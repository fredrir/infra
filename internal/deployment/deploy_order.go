package deployment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/fredrir/infra/internal/process"
)

// Order is the receipt kept beside a project: what is deployed and, when the
// request said so, which workflow run built it.
type Order struct {
	Schema   int    `json:"schema"`
	Image    string `json:"image"`
	Revision string `json:"revision"`
	Digest   string `json:"digest"`
	RunID    uint64 `json:"run_id,omitempty"`
	Attempt  uint64 `json:"attempt,omitempty"`
}

func DecodeOrder(data []byte) (Order, error) {
	var order Order
	if err := json.Unmarshal(data, &order); err != nil {
		return order, err
	}
	if order.Schema != 1 || !revisionPattern.MatchString(order.Revision) || !imageReferencePattern.MatchString(order.Image+"@"+order.Digest) || (order.RunID == 0) != (order.Attempt == 0) {
		return order, fmt.Errorf("deployment receipt does not describe a deployed image")
	}
	return order, nil
}

func checkDeploymentOrder(candidate, accepted Order) error {
	if candidate.Image != accepted.Image {
		return fmt.Errorf("deployment receipt belongs to %s", accepted.Image)
	}
	// The comparison needs a run on both sides; a request or a receipt without one is not ordered.
	if candidate.RunID == 0 || accepted.RunID == 0 {
		return nil
	}
	if candidate.RunID < accepted.RunID || (candidate.RunID == accepted.RunID && candidate.Attempt < accepted.Attempt) {
		return fmt.Errorf("stale deployment run %d/%d; run %d/%d is deployed", candidate.RunID, candidate.Attempt, accepted.RunID, accepted.Attempt)
	}
	return nil
}

func deploymentReceiptPath(project, image string) string {
	return path.Join(project, ".deployments", image[strings.LastIndex(image, "/")+1:]+".json")
}

func checkLocalDeploymentOrder(root fs.FS, receipt string, candidate Order) error {
	for _, name := range []string{path.Dir(receipt), receipt} {
		info, err := fs.Lstat(root, name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("deployment receipt must not traverse symlinks")
		}
	}
	data, err := fs.ReadFile(root, receipt)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	accepted, err := DecodeOrder(data)
	if err != nil {
		return err
	}
	return checkDeploymentOrder(candidate, accepted)
}

func encodeDeploymentOrder(order Order) ([]byte, error) {
	data, err := json.MarshalIndent(order, "", "  ")
	return append(data, '\n'), err
}

func checkFetchedDeploymentOrder(ctx context.Context, runner process.Runner, path string, candidate Order) error {
	listed, err := runner.Output(ctx, "git", "ls-tree", "--name-only", "FETCH_HEAD", "--", path)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(listed)) == "" {
		return nil
	}
	data, err := runner.Output(ctx, "git", "show", "FETCH_HEAD:"+path)
	if err != nil {
		return err
	}
	accepted, err := DecodeOrder(data)
	if err != nil {
		return err
	}
	return checkDeploymentOrder(candidate, accepted)
}
