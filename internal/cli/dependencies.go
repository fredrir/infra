package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/fredrir/infra/internal/ci"
	"github.com/fredrir/infra/internal/dependencies"
	"github.com/fredrir/infra/internal/fluxartifacts"
	"github.com/fredrir/infra/internal/process"
	"github.com/fredrir/infra/internal/terminal"
	"github.com/spf13/cobra"
)

var lockPlatforms = []string{"linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64"}

const upstreamResponseTimeout = 30 * time.Second

// synchronization supplies the steps of a synchronization that run a tool:
// tofu for provider locks, go for module requirements, flux for its component
// manifests, uv for the Python lock. base names the revision whose files the
// working tree is compared with; an empty base skips the comparisons.
func synchronization(command *cobra.Command, root, base string) dependencies.Options {
	output := command.ErrOrStderr()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = upstreamResponseTimeout
	options := dependencies.Options{
		Client:   &http.Client{Transport: transport},
		Previous: committed(command.Context(), root, base, dependencies.File),
		Resolved: func(change dependencies.Change) { fmt.Fprintln(output, change) },
	}
	options.LockProviders = func(ctx context.Context, directory string) error {
		tofu := process.Runner{Stdout: output, Stderr: output}
		if err := tofu.Run(ctx, "tofu", "-chdir="+directory, "get"); err != nil {
			return err
		}
		lock := filepath.Join(directory, ".terraform.lock.hcl")
		stale, err := os.ReadFile(lock)
		if err != nil {
			return err
		}
		if err := os.Remove(lock); err != nil {
			return err
		}
		arguments := []string{"-chdir=" + directory, "providers", "lock"}
		for _, platform := range lockPlatforms {
			arguments = append(arguments, "-platform="+platform)
		}
		if err := tofu.Run(ctx, "tofu", arguments...); err != nil {
			return errors.Join(err, os.WriteFile(lock, stale, 0o644))
		}
		return nil
	}
	options.RequireModule = func(ctx context.Context, directory, module, version string) error {
		golang := process.Runner{Dir: directory, Stdout: output, Stderr: output}
		if err := golang.Run(ctx, "go", "get", module+"@"+version); err != nil {
			return err
		}
		return golang.Run(ctx, "go", "mod", "tidy")
	}
	options.ExportFlux = func(ctx context.Context, version string, components []string) ([]byte, error) {
		flux, err := fluxAt(ctx, root, version)
		if err != nil {
			return nil, err
		}
		if flux != "flux" {
			defer os.RemoveAll(filepath.Dir(flux))
		}
		return process.Runner{Stderr: output}.Output(ctx, flux, "install", "--export", "--components="+strings.Join(components, ","))
	}
	options.Generate = func(ctx context.Context, root string) ([]string, error) {
		var changed []string
		if _, err := os.Stat(filepath.Join(root, "platform/clusters/production/root.yaml")); err == nil {
			before := contents(root, fluxArtifacts)
			if err := fluxartifacts.Run(root, false); err != nil {
				return nil, err
			}
			for path, content := range contents(root, fluxArtifacts) {
				if before[path] != content {
					changed = append(changed, path)
				}
			}
			slices.Sort(changed)
		}
		project, err := os.ReadFile(filepath.Join(root, "pyproject.toml"))
		if earlier := committed(ctx, root, base, "pyproject.toml"); err == nil && earlier != nil && !bytes.Equal(project, earlier) {
			before, _ := os.ReadFile(filepath.Join(root, "uv.lock"))
			if err := (process.Runner{Dir: root, Stdout: output, Stderr: output}).Run(ctx, "uv", "lock"); err != nil {
				return nil, err
			}
			if after, _ := os.ReadFile(filepath.Join(root, "uv.lock")); !bytes.Equal(before, after) {
				changed = append(changed, "uv.lock")
			}
		}
		return changed, nil
	}
	return options
}

const fluxArtifacts = "platform/clusters/production/artifacts"

func contents(root, directory string) map[string]string {
	files := map[string]string{}
	entries, _ := os.ReadDir(filepath.Join(root, directory))
	for _, entry := range entries {
		if data, err := os.ReadFile(filepath.Join(root, directory, entry.Name())); err == nil {
			files[directory+"/"+entry.Name()] = string(data)
		}
	}
	return files
}

// committed returns a file as a revision holds it, or nil when there is no
// such revision or file to compare with.
func committed(ctx context.Context, root, revision, path string) []byte {
	if revision == "" {
		return nil
	}
	data, err := process.Runner{Dir: root}.Output(ctx, "git", "show", revision+":./"+path)
	if err != nil {
		return nil
	}
	return data
}

// fluxAt returns a flux command of the given version: the one on PATH when
// it matches, otherwise the release for this machine in a temporary directory
// that the caller removes. The catalog holds the checksum of the linux/amd64
// asset only, so other platforms are compared with the checksums file of the
// same release.
func fluxAt(ctx context.Context, root, version string) (string, error) {
	if installed, err := (process.Runner{}).Output(ctx, "flux", "--version"); err == nil && strings.TrimSpace(string(installed)) == "flux version "+version {
		return "flux", nil
	}
	catalog, err := dependencies.Load(root)
	if err != nil {
		return "", err
	}
	address, err := catalog.Value(dependencies.Tools, "flux", "url")
	if err != nil {
		return "", err
	}
	checksum, err := catalog.Value(dependencies.Tools, "flux", "sha256")
	if err != nil {
		return "", err
	}
	client := ci.NewToolClient()
	if platform := runtime.GOOS + "_" + runtime.GOARCH; platform != "linux_amd64" {
		address = strings.Replace(address, "linux_amd64", platform, 1)
		asset := path.Base(address)
		listing := strings.TrimSuffix(address, asset) + "flux_" + version + "_checksums.txt"
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, listing, nil)
		if err != nil {
			return "", err
		}
		response, err := client.Do(request)
		if err != nil {
			return "", err
		}
		sums, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK {
			return "", errors.Join(fmt.Errorf("%s: %s", listing, response.Status), err)
		}
		checksum = ""
		for _, line := range strings.Split(string(sums), "\n") {
			if fields := strings.Fields(line); len(fields) == 2 && fields[1] == asset {
				checksum = fields[0]
			}
		}
		if checksum == "" {
			return "", fmt.Errorf("%s lists no %s", listing, asset)
		}
	}
	directory, err := os.MkdirTemp("", "infra-flux-")
	if err != nil {
		return "", err
	}
	flux := filepath.Join(directory, "flux")
	if err := ci.InstallTool(ctx, client, ci.ToolAsset{URL: address, Digest: checksum, Member: "flux"}, flux, ""); err != nil {
		return "", errors.Join(fmt.Errorf("install flux %s: %w", version, err), os.RemoveAll(directory))
	}
	return flux, nil
}

func newPinnedDependenciesCommand() *cobra.Command {
	var root, base string
	var check bool
	command := &cobra.Command{Use: "deps", Short: "Apply " + dependencies.File, RunE: missingCommand}
	sync := &cobra.Command{Use: "sync", Short: "Write " + dependencies.File + " into everything that follows from it", Long: "Writes the versions of " + dependencies.File + ` into their consumers and regenerates what follows
from them: provider locks, Go module requirements, the Flux components, the
Flux artifacts and the Python lock.

Entries edited since --base first have their digests, checksums and revisions
looked up, so a version typed by hand is enough. The paths that changed are
printed one per line.`, Args: cobra.NoArgs, RunE: func(command *cobra.Command, _ []string) error {
		if check {
			return dependencies.Check(root)
		}
		if command.Flags().Changed("base") && base != "" && committed(command.Context(), root, base, dependencies.File) == nil {
			return fmt.Errorf("revision %s holds no %s", base, dependencies.File)
		}
		changed, err := dependencies.Sync(command.Context(), root, synchronization(command, root, base))
		for _, path := range changed {
			fmt.Fprintln(command.OutOrStdout(), path)
		}
		return err
	}}
	sync.Flags().StringVar(&root, "root", ".", "Repository root")
	sync.Flags().StringVar(&base, "base", "HEAD", "Revision that edits are compared with; empty skips the lookups")
	sync.Flags().BoolVar(&check, "check", false, "Report consumers that differ, without writing or looking anything up")
	command.AddCommand(sync)
	return command
}

func newUpgradeCommand() *cobra.Command {
	var root string
	var major, dryRun bool
	command := &cobra.Command{Use: "upgrade [SECTION|SECTION.NAME]...", Short: "Move " + dependencies.File + " and its consumers to the newest upstream versions", RunE: func(command *cobra.Command, selected []string) error {
		changes, err := dependencies.Upgrade(command.Context(), root, dependencies.UpgradeOptions{
			Options: synchronization(command, root, "HEAD"), Only: selected, Major: major, DryRun: dryRun,
		})
		for _, change := range changes {
			fmt.Fprintln(command.OutOrStdout(), colorChange(terminal.For(command.OutOrStdout()), change))
		}
		return err
	}}
	command.Flags().StringVar(&root, "root", ".", "Repository root")
	command.Flags().BoolVar(&major, "major", false, "Cross major versions")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "Report without writing")
	return command
}

func colorChange(colors terminal.Palette, change dependencies.Change) dependencies.Change {
	if change.From != change.To {
		change.To = colors.Paint(terminal.Green, change.To)
	}
	change.Dependency = colors.Paint(terminal.Cyan, change.Dependency)
	return change
}
