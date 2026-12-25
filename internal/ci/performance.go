package ci

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/fredrir/infra/internal/process"
)

type StageReport struct {
	Stage           string    `json:"stage"`
	Started         time.Time `json:"started"`
	DurationSeconds float64   `json:"duration_seconds"`
	Success         bool      `json:"success"`
	ExitCode        int       `json:"exit_code"`
	CPUSeconds      float64   `json:"cpu_seconds"`
	PeakMemoryBytes int64     `json:"peak_memory_bytes"`
	Error           string    `json:"error,omitempty"`
}

// Measure runs a command and records how long it took. With a directory it
// writes STAGE.json there: Dockerfiles in other repositories copy that
// directory out of the stage that ran the command, so it is created even when
// the command fails.
func Measure(ctx context.Context, runner process.Runner, stage, directory string, command []string) (StageReport, error) {
	report := StageReport{Stage: stage, Started: time.Now().UTC(), ExitCode: -1}
	if !regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`).MatchString(stage) || len(command) == 0 {
		return report, errors.New("stage and command required")
	}
	result, err := runner.Invoke(ctx, process.Options{Name: command[0], Args: command[1:], Dir: runner.Dir, Env: append(os.Environ(), runner.Env...), Stdout: runner.Stdout, Stderr: runner.Stderr, KillGrace: 10 * time.Second})
	report.DurationSeconds = time.Since(report.Started).Seconds()
	report.ExitCode = result.ExitCode
	report.CPUSeconds, report.PeakMemoryBytes = result.CPUSeconds, result.PeakMemoryBytes
	report.Success = err == nil
	if err != nil {
		report.Error = err.Error()
	}
	if directory != "" {
		if writeErr := os.MkdirAll(directory, 0755); writeErr != nil {
			return report, errors.Join(err, writeErr)
		}
		data, writeErr := json.MarshalIndent(report, "", "  ")
		if writeErr == nil {
			writeErr = os.WriteFile(filepath.Join(directory, stage+".json"), append(data, '\n'), 0600)
		}
		err = errors.Join(err, writeErr)
	}
	return report, err
}
