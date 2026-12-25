package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/fredrir/infra/internal/ci"
	"github.com/fredrir/infra/internal/images"
	"github.com/fredrir/infra/internal/kata"
	"github.com/fredrir/infra/internal/reconcile"
	"github.com/spf13/cobra"

	"dagger.io/dagger"
)

func Run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if filepath.Base(os.Args[0]) == "nix-hash" {
		return ci.NixHash(args, stdout)
	}
	if filepath.Base(os.Args[0]) == "MAKEDEV" {
		return kata.MakeDevices(ctx, args, stderr)
	}
	root := &cobra.Command{Use: "infra", Short: "Build, verify, and operate infrastructure", SilenceUsage: true, SilenceErrors: true}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetArgs(args)
	ci := &cobra.Command{Use: "ci", Short: "Continuous integration commands", RunE: missingCommand}
	ci.AddCommand(newPlanImagesCommand(), newPinImagesCommand(), newAffectedProjectCommand())
	root.AddCommand(ci, newPipelineCommand(), newDoctorCommand(), &cobra.Command{
		Use: "version", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			info, ok := debug.ReadBuildInfo()
			if !ok {
				return errors.New("build information unavailable")
			}
			_, err := fmt.Fprint(cmd.OutOrStdout(), info.String())
			return err
		},
	})
	root.AddCommand(newReconcileCommand(), newKataCommand(), newPlatformCommand(), newArtifactCommand(), newOperationsCommand(), newDevCommand(), newPinnedDependenciesCommand(), newUpgradeCommand())
	registerAutomationCommands(root, ci)
	registerCompletions(root)
	colorHelp(root)
	return root.ExecuteContext(ctx)
}

func missingCommand(cmd *cobra.Command, _ []string) error {
	return fmt.Errorf("%s requires a subcommand", cmd.CommandPath())
}

func newPlanImagesCommand() *cobra.Command {
	var root, catalog, registry, output string
	var refresh bool
	var timeout time.Duration
	cmd := &cobra.Command{Use: "plan-images", Short: "Print the pending image build matrix", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if timeout <= 0 {
				return errors.New("timeout must be positive")
			}
			planner := images.Planner{Root: root, Registry: registry, Refresh: refresh, Client: &http.Client{Timeout: timeout}, Log: cmd.ErrOrStderr()}
			plan, err := planner.Plan(cmd.Context(), catalog)
			if err != nil {
				return err
			}
			data, err := json.Marshal(plan)
			if err != nil {
				return err
			}
			if output != "" {
				file, err := os.OpenFile(output, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				if err != nil {
					return err
				}
				_, writeErr := fmt.Fprintf(file, "images=%s\n", data)
				if err := errors.Join(writeErr, file.Close()); err != nil {
					return err
				}
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\n", data)
			return err
		}}
	cmd.Flags().StringVar(&root, "root", ".", "Repository directory")
	cmd.Flags().StringVar(&catalog, "catalog", "images/catalog.yaml", "Image catalog relative to repository")
	cmd.Flags().StringVar(&registry, "registry", envDefault("REGISTRY_URL", "https://ghcr.io"), "Registry URL")
	cmd.Flags().BoolVar(&refresh, "refresh", os.Getenv("REFRESH") == "true", "Build all images")
	cmd.Flags().StringVar(&output, "github-output", os.Getenv("GITHUB_OUTPUT"), "GitHub Actions output file")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "Registry request timeout")
	return cmd
}

func newPinImagesCommand() *cobra.Command {
	var root, catalog, registry string
	var push bool
	var timeout time.Duration
	cmd := &cobra.Command{Use: "pin-images", Short: "Write the digests of the built images into the files that name them", Long: `For each image of the catalog, looks up the digest the registry holds under
the tag that names the inputs of the image at HEAD, and writes that digest
wherever a tracked file names the image by digest. The Flux artifacts are
generated again when a file changed. An image that is not built from these
inputs yet keeps the digest it has.

The paths that changed are printed one per line. With --push the newest main
is fetched and checked out first, and the result is committed and pushed
there.`, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if timeout <= 0 {
				return errors.New("timeout is not positive")
			}
			planner := images.Planner{Root: root, Registry: registry, Client: &http.Client{Timeout: timeout}, Log: cmd.ErrOrStderr()}
			write := planner.Pin
			if push {
				write = planner.Follow
			}
			pinned, err := write(cmd.Context(), catalog, synchronization(cmd, root, "HEAD").Generate)
			for _, path := range pinned.Paths {
				fmt.Fprintln(cmd.OutOrStdout(), path)
			}
			return err
		}}
	cmd.Flags().StringVar(&root, "root", ".", "Repository directory")
	cmd.Flags().StringVar(&catalog, "catalog", "images/catalog.yaml", "Image catalog relative to repository")
	cmd.Flags().StringVar(&registry, "registry", envDefault("REGISTRY_URL", "https://ghcr.io"), "Registry URL")
	cmd.Flags().BoolVar(&push, "push", false, "Pin the newest main and push the result there")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "Registry request timeout")
	return cmd
}

func envDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

const (
	exitRetry            = 75
	exitConditionFailure = 255
)

func ExitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.As(err, new(conditionFailure)):
		return exitConditionFailure
	case reconcile.Retryable(err):
		return exitRetry
	default:
		return 1
	}
}

const errorOutputLines = 20

func ErrorMessage(err error) string {
	var exec *dagger.ExecError
	if !errors.As(err, &exec) {
		return err.Error()
	}
	message := []string{fmt.Sprintf("%s exited with status %d", strings.Join(exec.Cmd, " "), exec.ExitCode)}
	for _, output := range []string{exec.Stdout, exec.Stderr} {
		if output = lastLines(output, errorOutputLines); output != "" {
			message = append(message, output)
		}
	}
	return strings.Join(message, "\n")
}

func lastLines(text string, count int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.Join(lines[max(0, len(lines)-count):], "\n")
}
