package dev

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/fredrir/infra/internal/process"
	"github.com/fredrir/infra/internal/terminal"
)

type Suite struct {
	Name           string
	Package        string
	Test           string
	Tools          []string
	Env            []string
	RootVariable   string
	BinaryVariable string
	Engine         string
	Hosts          []string
}

var Suites = []Suite{
	{Name: "onboarding", Package: "./internal/projects", Test: "^TestNativeOnboardingQualification$", Tools: []string{"age-keygen", "sops", "helm", "kustomize"}, Env: []string{"INFRA_ONBOARD_INTEGRATION=1"}, RootVariable: "INFRA_TEST_SOURCE_ROOT"},
	{Name: "image", Package: "./internal/pipeline", Test: "^TestDaggerImageBuildSelectsStageAndPreservesLiteralBuildArguments$", RootVariable: "INFRA_DAGGER_IMAGE_TEST_ROOT", Engine: "build"},
	{Name: "reconcile-plan", Package: "./internal/reconcile", Test: "^TestSavedExpansionProofWithLocalTofu$", Tools: []string{"tofu"}, Env: []string{"INFRA_RECONCILE_PLAN_QUALIFY=1"}},
	{Name: "publishing", Package: "./internal/reconcile", Test: "^TestPublishingQualification$", Env: []string{"INFRA_PUBLISHING_QUALIFY=1"}, RootVariable: "INFRA_TEST_SOURCE_ROOT"},
	{Name: "kustomize", Package: "./internal/kustomize", Test: "^TestBuildMatchesKubectlOnRepositoryOverlays$", Tools: []string{"kubectl"}, Env: []string{"INFRA_KUSTOMIZE_QUALIFY=1"}, RootVariable: "INFRA_TEST_SOURCE_ROOT"},
	{Name: "packages", Package: "./internal/packages", Test: "Qualification$", Tools: []string{"nfpm", "gpg", "openssl", "go"}, Env: []string{"INFRA_PACKAGE_QUALIFY=1"}, BinaryVariable: "INFRA_QUALIFICATION_BINARY", Engine: "build"},
	{Name: "kata", Package: "./internal/kata", Test: "^TestDaggerExecutesBoundedWorker$", Env: []string{"INFRA_KATA_ENGINE_TEST=1"}, BinaryVariable: "INFRA_KATA_BINARY", Engine: "kata"},
	{Name: "reconciler", Package: "./internal/reconciler", Test: "^TestReconcilerQualification$", Tools: []string{"sops"}, Env: []string{"INFRA_RECONCILER_QUALIFY=1"}, RootVariable: "INFRA_TEST_SOURCE_ROOT", BinaryVariable: "INFRA_QUALIFICATION_BINARY", Hosts: []string{"dev-reconciler-1"}},
	{Name: "engine-policy", Package: "./internal/dev", Test: "^TestStartedEngineAppliesItsCachePolicy$", Env: []string{"INFRA_ENGINE_POLICY_TEST=1"}, RootVariable: "INFRA_TEST_SOURCE_ROOT"},
	{Name: "admission-flood", Package: "./internal/platformops", Test: "^TestRunnerAdmissionFloodOnOneRepositorySocketDoesNotDelayAnother$", Env: []string{"INFRA_ADMISSION_FLOOD_TEST=1"}},
}

func SuiteNames() []string {
	names := make([]string, 0, len(Suites))
	for _, suite := range Suites {
		names = append(names, suite.Name)
	}
	return names
}

type QualifyOptions struct {
	State  State
	Runner process.Runner
	Suite  string
	Args   []string
	Stdout io.Writer
	Stderr io.Writer
	Log    io.Writer
}

func Qualify(ctx context.Context, opts QualifyOptions) error {
	var suite Suite
	found := false
	for _, candidate := range Suites {
		if candidate.Name == opts.Suite {
			suite, found = candidate, true
		}
	}
	if !found {
		return fmt.Errorf("unknown suite %q; suites: %s", opts.Suite, strings.Join(SuiteNames(), ", "))
	}
	if opts.Runner.Dir == "" {
		opts.Runner.Dir = opts.State.Root
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	var missing []string
	for _, tool := range suite.Tools {
		if _, err := opts.State.toolPath(tool); err != nil {
			missing = append(missing, tool)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("suite %s requires %s; run infra dev setup or install them", suite.Name, strings.Join(missing, ", "))
	}
	root, err := filepath.Abs(opts.State.Root)
	if err != nil {
		return err
	}
	tools, err := filepath.Abs(opts.State.Tools())
	if err != nil {
		return err
	}
	env := append([]string{"PATH=" + opts.State.devPath(tools)}, suite.Env...)
	if suite.RootVariable != "" {
		env = append(env, suite.RootVariable+"="+root)
	}
	if suite.BinaryVariable != "" {
		binary, err := filepath.Abs(filepath.Join(opts.State.Bin(), "infra"))
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(binary), 0o755); err != nil {
			return err
		}
		builder := opts.Runner
		builder.Env = append(append([]string{}, opts.Runner.Env...), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
		if err := builder.Run(ctx, "go", "build", "-trimpath", "-o", binary, "./cmd/infra"); err != nil {
			return fmt.Errorf("build qualification binary: %w", err)
		}
		terminal.Step(opts.Log, "Built:", binary)
		env = append(env, suite.BinaryVariable+"="+binary)
	}
	if suite.Engine != "" {
		status, err := StartEngine(ctx, EngineOptions{State: opts.State, Runner: opts.Runner, Profile: EngineProfiles()[suite.Engine], Log: opts.Log})
		if err != nil {
			return err
		}
		env = append(env, "_EXPERIMENTAL_DAGGER_RUNNER_HOST="+status.RunnerHost)
	}
	if len(suite.Hosts) > 0 {
		if _, err := HostsUp(ctx, HostsOptions{State: opts.State, Nodes: suite.Hosts, Runner: opts.Runner, Log: opts.Log}); err != nil {
			return err
		}
	}
	arguments := append([]string{"test", "-count=1", "-v", "-run", suite.Test, suite.Package}, opts.Args...)
	terminal.Step(opts.Log, "Suite:", suite.Name, strings.Join(arguments, " "))
	_, err = execute(ctx, opts.Runner, process.Options{Name: "go", Args: arguments, Env: env, Stdout: opts.Stdout, Stderr: opts.Stderr})
	return err
}
