package ci

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/fredrir/infra/internal/process"
)

func TestMeasureWritesItsReportForPassingAndFailingCommands(t *testing.T) {
	for _, test := range []struct {
		name string
		code int
		err  error
	}{{name: "passing"}, {name: "failing", code: 7, err: errors.New("failed check")}} {
		t.Run(test.name, func(t *testing.T) {
			directory := filepath.Join(t.TempDir(), "reports")
			runner := process.Runner{Execute: func(context.Context, process.Options) (process.Result, error) {
				return process.Result{ExitCode: test.code}, test.err
			}}
			report, err := Measure(context.Background(), runner, "checks", directory, []string{"check"})
			if (err == nil) != (test.err == nil) || report.Success != (test.err == nil) || report.ExitCode != test.code {
				t.Fatalf("report %+v with error %v, command returned %d and %v", report, err, test.code, test.err)
			}
			data, err := os.ReadFile(filepath.Join(directory, "checks.json"))
			if err != nil {
				t.Fatal(err)
			}
			var written StageReport
			if err := json.Unmarshal(data, &written); err != nil || written.Stage != "checks" || written.ExitCode != test.code {
				t.Fatalf("written report %s: %v", data, err)
			}
		})
	}
}

func TestMeasureWithoutAStageOrCommandRunsNothing(t *testing.T) {
	runner := process.Runner{Execute: func(context.Context, process.Options) (process.Result, error) {
		t.Fatal("command ran")
		return process.Result{}, nil
	}}
	if _, err := Measure(context.Background(), runner, "Not A Stage", "", []string{"check"}); err == nil {
		t.Error("stage name with spaces accepted")
	}
	if _, err := Measure(context.Background(), runner, "checks", "", nil); err == nil {
		t.Error("empty command accepted")
	}
}
