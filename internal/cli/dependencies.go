package cli

import (
	"context"
	"fmt"

	"github.com/fredrir/infra/internal/dependencies"
	"github.com/fredrir/infra/internal/process"
	"github.com/spf13/cobra"
)

var lockPlatforms = []string{"linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64"}

func newPinnedDependenciesCommand() *cobra.Command {
	var root string
	var check bool
	command := &cobra.Command{Use: "deps", Short: "Apply " + dependencies.File, RunE: missingCommand}
	sync := &cobra.Command{Use: "sync", Short: "Write pinned versions into their consumers", Args: cobra.NoArgs, RunE: func(command *cobra.Command, _ []string) error {
		if check {
			return dependencies.Check(root)
		}
		changed, err := dependencies.Sync(command.Context(), root, dependencies.Options{LockProviders: func(ctx context.Context, directory string) error {
			arguments := []string{"-chdir=" + directory, "providers", "lock"}
			for _, platform := range lockPlatforms {
				arguments = append(arguments, "-platform="+platform)
			}
			return process.Runner{Stdout: command.ErrOrStderr(), Stderr: command.ErrOrStderr()}.Run(ctx, "tofu", arguments...)
		}})
		for _, path := range changed {
			fmt.Fprintln(command.OutOrStdout(), path)
		}
		return err
	}}
	sync.Flags().StringVar(&root, "root", ".", "Repository root")
	sync.Flags().BoolVar(&check, "check", false, "Reject consumers that differ")
	command.AddCommand(sync)
	return command
}
