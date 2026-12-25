package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"dagger.io/dagger"
)

type ImageOptions struct {
	CheckTarget     string
	Target          string
	CheckOnly       bool
	InfraBinary     string
	SourceURL       string
	Revision        string
	Root            string
	Context         string
	Dockerfile      string
	Image           string
	Platform        string
	BuildArgs       map[string]string
	TestCommand     string
	TestShell       string
	RegistryUser    string
	RegistryToken   string
	Export          string
	ExportDirectory string
	Log             io.Writer
}

const layerCompression = dagger.ImageLayerCompressionZstd

func Image(ctx context.Context, opts ImageOptions) (string, error) {
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	if opts.Image == "" && opts.Export == "" && opts.ExportDirectory == "" && !opts.CheckOnly {
		return "", errors.New("image reference or export path required")
	}
	if !filepath.IsLocal(opts.Dockerfile) {
		root, err := filepath.Abs(opts.Root)
		relative, relativeErr := filepath.Rel(root, opts.Dockerfile)
		if !filepath.IsAbs(opts.Dockerfile) || err != nil || relativeErr != nil || !filepath.IsLocal(relative) {
			return "", errors.New("Dockerfile must be relative to the working directory or inside the infrastructure checkout")
		}
	}
	for _, target := range []string{opts.Target, opts.CheckTarget} {
		if target != "" && !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`).MatchString(target) {
			return "", errors.New("invalid Dockerfile target")
		}
	}
	if info, err := os.Stat(opts.Dockerfile); err != nil || !info.Mode().IsRegular() {
		return "", errors.New("Dockerfile must be an existing regular file")
	}
	recipe, err := os.ReadFile(opts.Dockerfile)
	if err != nil {
		return "", err
	}
	config, err := ReadToolchain(opts.Root)
	if err != nil {
		return "", err
	}
	client, err := dagger.Connect(ctx, dagger.WithLogOutput(opts.Log))
	if err != nil {
		return "", err
	}
	defer client.Close()
	version, err := client.Version(ctx)
	if err != nil {
		return "", err
	}
	if strings.TrimPrefix(version, "v") != config.Dagger {
		return "", fmt.Errorf("Dagger %s required, got %s", config.Dagger, version)
	}
	engine, found, err := inspectEngine(ctx)
	if err != nil {
		fmt.Fprintf(opts.Log, "warning: %v; Go builds keep their Containerfile defaults\n", err)
	}
	if found {
		if opts.BuildArgs == nil {
			opts.BuildArgs = map[string]string{}
		}
		for name, value := range goBuildArgs(engine) {
			if _, set := opts.BuildArgs[name]; !set {
				opts.BuildArgs[name] = value
			}
		}
	}
	var args []dagger.BuildArg
	for name, value := range opts.BuildArgs {
		args = append(args, dagger.BuildArg{Name: name, Value: value})
	}
	sort.Slice(args, func(i, j int) bool { return args[i].Name < args[j].Name })
	source := client.Host().Directory(opts.Context, dagger.HostDirectoryOpts{Gitignore: true, Exclude: []string{".git", "dist", "bazel-*", ".cache", ".direnv", ".venv", ".infra-artifacts", ".infra-build-recipe", ".infra-reports", ".infra-deploy", "**/.terraform", ".env", ".env.*", "**/.env", "**/.env.*"}})
	source = client.Container().From(config.Image).
		WithDirectory("/infra-source", source).
		WithExec([]string{"chmod", "-R", "u=rwX,go=rX,a-s,a-t", "/infra-source"}).
		Directory("/infra-source").
		WithFile(".infra.Containerfile", client.Host().File(opts.Dockerfile), dagger.DirectoryWithFileOpts{Permissions: 0o644})
	if opts.InfraBinary != "" && strings.Contains(string(recipe), ".infra-artifacts/infra") {
		source = source.WithFile(".infra-artifacts/infra", client.Host().File(opts.InfraBinary), dagger.DirectoryWithFileOpts{Permissions: 0o755})
	}
	if opts.CheckTarget != "" {
		checks := source.DockerBuild(dagger.DirectoryDockerBuildOpts{Platform: dagger.Platform(opts.Platform), Dockerfile: ".infra.Containerfile", Target: opts.CheckTarget, BuildArgs: args})
		if _, err := checks.Sync(ctx); err != nil {
			return "", fmt.Errorf("check target %s: %w", opts.CheckTarget, err)
		}
	}
	container := source.DockerBuild(dagger.DirectoryDockerBuildOpts{Platform: dagger.Platform(opts.Platform), Dockerfile: ".infra.Containerfile", Target: opts.Target, BuildArgs: args})
	if opts.SourceURL != "" {
		container = container.WithLabel("org.opencontainers.image.source", opts.SourceURL)
	}
	if opts.Revision != "" {
		container = container.WithLabel("org.opencontainers.image.revision", opts.Revision)
	}
	started := time.Now()
	if _, err := container.Sync(ctx); err != nil {
		return "", err
	}
	fmt.Fprintf(opts.Log, "image-stage name=runtime-build duration_seconds=%.6f\n", time.Since(started).Seconds())
	if opts.TestCommand != "" {
		shell := opts.TestShell
		if shell == "" {
			shell = "sh"
		}
		arguments := []string{shell, "-euc", opts.TestCommand}
		if shell == "bash" {
			arguments = []string{shell, "-euo", "pipefail", "-c", opts.TestCommand}
		}
		started = time.Now()
		code, err := container.WithExec(arguments, dagger.ContainerWithExecOpts{Expect: dagger.ReturnTypeAny}).ExitCode(ctx)
		if err != nil {
			return "", fmt.Errorf("image verification: %w", err)
		}
		if code != 0 {
			return "", fmt.Errorf("image verification exited with status %d", code)
		}
		fmt.Fprintf(opts.Log, "image-stage name=verification duration_seconds=%.6f\n", time.Since(started).Seconds())
	}
	if opts.CheckOnly {
		return "", nil
	}
	if opts.Export != "" {
		if _, err := container.Export(ctx, opts.Export, dagger.ContainerExportOpts{ForcedCompression: layerCompression}); err != nil {
			return "", err
		}
	}
	if opts.ExportDirectory != "" {
		if _, err := container.Rootfs().Export(ctx, opts.ExportDirectory); err != nil {
			return "", err
		}
	}
	if opts.Image == "" {
		return "", nil
	}
	if opts.RegistryToken != "" {
		host, _, found := strings.Cut(opts.Image, "/")
		if !found || opts.RegistryUser == "" {
			return "", errors.New("registry credentials need an image with a registry host, and a registry user")
		}
		container = container.WithRegistryAuth(host, opts.RegistryUser, client.SetSecret("registry-token", opts.RegistryToken))
	}
	started = time.Now()
	result, err := container.Publish(ctx, opts.Image, dagger.ContainerPublishOpts{ForcedCompression: layerCompression})
	fmt.Fprintf(opts.Log, "image-stage name=publication duration_seconds=%.6f\n", time.Since(started).Seconds())
	return result, err
}
