package pipeline

import (
	"context"
	"errors"

	"github.com/fredrir/infra/internal/ci"
)

func CheckFast(ctx context.Context, opts Options) (Report, error) {
	ctx, cancel := context.WithTimeout(ctx, ci.CheckBudget)
	defer cancel()
	opts.Operation, opts.GeneratedBuildCheck = "test", true
	report, err := Run(ctx, opts)
	return report, errors.Join(err, ctx.Err())
}
