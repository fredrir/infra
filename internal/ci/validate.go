package ci

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"github.com/fredrir/infra/internal/dependencies"
	"github.com/fredrir/infra/internal/fluxartifacts"
	"github.com/fredrir/infra/internal/kustomize"
	"github.com/fredrir/infra/internal/process"
	"golang.org/x/sync/errgroup"
)

func validationInputs(ctx context.Context, runner process.Runner, before string) ([]byte, error) {
	var files []byte
	var err error
	if revisionPattern.MatchString(before) {
		_, present := runner.Output(ctx, "git", "cat-file", "-e", before+"^{commit}")
		if present != nil {
			runner.Run(ctx, "git", "fetch", "--quiet", "--depth=1", "origin", before)
			_, present = runner.Output(ctx, "git", "cat-file", "-e", before+"^{commit}")
		}
		if present == nil {
			files, err = runner.Output(ctx, "git", "diff", "--name-only", "--no-renames", before, "HEAD")
			if err != nil {
				return nil, err
			}
		}
	}
	if files == nil {
		files, err = runner.Output(ctx, "git", "ls-files")
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

func declarationChanged(files []byte, inputs func(string) bool) bool {
	return slices.ContainsFunc(strings.Split(string(files), "\n"), inputs)
}

func matching(pattern string) func(string) bool {
	return regexp.MustCompile(pattern).MatchString
}

var renderedTrees = matching(`^(platform/|charts/)`)

func kustomizationInputs(path string) bool {
	name := filepath.Base(path)
	return renderedTrees(path) && name != "BUILD" && name != "BUILD.bazel" && !strings.HasSuffix(name, ".bzl")
}

func rootTofuInputs(path string) bool {
	return path == "platform/clusters/production/settings.yaml" || strings.HasPrefix(path, "tofu/") && !strings.HasPrefix(path, "tofu/reconciler/") && !strings.HasSuffix(path, ".tftest.hcl")
}

func PrepareValidation(ctx context.Context, runner process.Runner, before string) error {
	files, err := validationInputs(ctx, runner, before)
	if err != nil {
		return err
	}
	if !declarationChanged(files, rootTofuInputs) {
		return nil
	}
	return runner.Run(ctx, "tofu", "-chdir=tofu", "init", "-backend=false", "-lockfile=readonly", "-input=false")
}

type concurrentCheck func(context.Context, process.Runner) error

func Validate(ctx context.Context, runner process.Runner, before string) error {
	files, err := validationInputs(ctx, runner, before)
	if err != nil {
		return err
	}
	checks, err := declarationChecks(runner.Dir, func(inputs func(string) bool) bool { return declarationChanged(files, inputs) })
	if err != nil {
		return err
	}
	return runChecks(ctx, runner, checks)
}

func declarationChecks(root string, changed func(func(string) bool) bool) ([]concurrentCheck, error) {
	command := func(name string, arguments ...string) concurrentCheck {
		return func(ctx context.Context, runner process.Runner) error { return runner.Run(ctx, name, arguments...) }
	}
	checks := []concurrentCheck{func(context.Context, process.Runner) error { return dependencies.Check(root) }}
	if changed(rootTofuInputs) {
		checks = append(checks, command("tofu", "-chdir=tofu", "validate", "-no-tests"))
	}
	if changed(matching(`^tofu/`)) {
		checks = append(checks, command("tofu", "-chdir=tofu", "fmt", "-check", "-recursive"))
	}
	if changed(matching(`^ansible/`)) {
		playbooks, err := filepath.Glob(filepath.Join(root, "ansible", "*.yml"))
		if err != nil {
			return nil, err
		}
		arguments := []string{"-i", "localhost,", "--syntax-check"}
		for _, playbook := range playbooks {
			relative, err := filepath.Rel(root, playbook)
			if err != nil {
				return nil, err
			}
			arguments = append(arguments, relative)
		}
		checks = append(checks, command("ansible-playbook", arguments...))
	}
	if changed(matching(`^(platform/projects/|platform/components/(policy|backup-job|repository-maintenance|backup-primary|object-store-trust)/|platform/clusters/production/|platform/generate/|internal/fluxartifacts/|internal/ci/validate\.go$)`)) {
		checks = append(checks, func(context.Context, process.Runner) error { return fluxartifacts.Check(root, kustomize.Build) })
	}
	if changed(kustomizationInputs) {
		directories, err := kustomizations(root)
		if err != nil {
			return nil, err
		}
		checks = append(checks, func(ctx context.Context, _ process.Runner) error {
			var failures []error
			for _, directory := range directories {
				if ctx.Err() != nil {
					break
				}
				_, err := kustomize.Build(filepath.Join(root, directory))
				failures = append(failures, err)
			}
			return errors.Join(append(failures, ctx.Err())...)
		})
	}
	if changed(matching(`^(charts/|tests/infra/fixtures/)`)) {
		checks = append(checks, command("helm", "lint", "charts/project", "--strict", "-f", "tests/infra/fixtures/values.yaml"))
	}
	if changed(matching(`^\.github/`)) {
		checks = append(checks, command("actionlint"))
	}
	return checks, nil
}

func kustomizations(root string) ([]string, error) {
	candidates := []string{"platform/clusters/production", "platform/components", "platform/projects"}
	for _, pattern := range []string{"platform/components/*", "platform/projects/*", "platform/projects/llunde-pyparser/*"} {
		matches, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			return nil, err
		}
		for _, match := range matches {
			info, err := os.Stat(match)
			if err != nil {
				return nil, err
			}
			if !info.IsDir() {
				continue
			}
			relative, err := filepath.Rel(root, match)
			if err != nil {
				return nil, err
			}
			candidates = append(candidates, relative)
		}
	}
	var directories []string
	for _, directory := range candidates {
		if _, err := os.Stat(filepath.Join(root, directory, "kustomization.yaml")); err == nil {
			directories = append(directories, directory)
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	return directories, nil
}

func runChecks(ctx context.Context, runner process.Runner, checks []concurrentCheck) error {
	transcripts := make([]transcript, len(checks))
	failures := make([]error, len(checks))
	finished := make([]chan struct{}, len(checks))
	for index := range finished {
		finished[index] = make(chan struct{})
	}
	var group errgroup.Group
	group.SetLimit(runtime.GOMAXPROCS(0))
	go func() {
		for index, check := range checks {
			group.Go(func() error {
				defer close(finished[index])
				isolated := runner
				isolated.Stdout, isolated.Stderr = transcripts[index].writer(runner.Stdout), transcripts[index].writer(runner.Stderr)
				failures[index] = runCheck(ctx, isolated, check)
				return nil
			})
		}
	}()
	for index := range checks {
		<-finished[index]
		transcripts[index].replay()
	}
	group.Wait()
	return errors.Join(failures...)
}

func runCheck(ctx context.Context, runner process.Runner, check concurrentCheck) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("declaration check panicked: %v\n%s", recovered, debug.Stack())
		}
	}()
	return check(ctx, runner)
}

type transcript struct {
	lock   sync.Mutex
	writes []transcriptWrite
}

type transcriptWrite struct {
	destination io.Writer
	data        []byte
}

type transcriptWriter struct {
	transcript  *transcript
	destination io.Writer
}

func (t *transcript) writer(destination io.Writer) io.Writer {
	if destination == nil {
		return nil
	}
	return transcriptWriter{transcript: t, destination: destination}
}

func (w transcriptWriter) Write(data []byte) (int, error) {
	w.transcript.lock.Lock()
	defer w.transcript.lock.Unlock()
	w.transcript.writes = append(w.transcript.writes, transcriptWrite{destination: w.destination, data: bytes.Clone(data)})
	return len(data), nil
}

func (t *transcript) replay() {
	t.lock.Lock()
	defer t.lock.Unlock()
	for _, write := range t.writes {
		write.destination.Write(write.data)
	}
}
