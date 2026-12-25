package ci

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/fredrir/infra/internal/deployment"
	"github.com/fredrir/infra/internal/kustomize"
	"github.com/fredrir/infra/internal/process"
)

func Deploy(ctx context.Context, runner process.Runner, options deployment.Options) error {
	return deployment.Deploy(ctx, runner, options, func(directory string) error {
		_, err := kustomize.Build(directory)
		return err
	})
}

func NotifyReconciler(ctx context.Context, address string, output io.Writer) error {
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return fmt.Errorf("invalid reconciler URL")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, nil)
	if err != nil {
		return err
	}
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
	if err == nil {
		response.Body.Close()
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			err = fmt.Errorf("HTTP %d", response.StatusCode)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		_, writeErr := fmt.Fprintln(output, "::warning::Flux was not notified; it reconciles on its next poll")
		return writeErr
	}
	return nil
}
