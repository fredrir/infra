package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/fredrir/infra/internal/dependencies"
	"github.com/fredrir/infra/internal/process"
	"github.com/fredrir/infra/internal/terminal"
	"github.com/spf13/cobra"
)

var lockPlatforms = []string{"linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64"}

const upstreamResponseTimeout = 30 * time.Second

func synchronization(command *cobra.Command) dependencies.Options {
	return dependencies.Options{LockProviders: func(ctx context.Context, directory string) error {
		tofu := process.Runner{Stdout: command.ErrOrStderr(), Stderr: command.ErrOrStderr()}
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
	}}
}

func newPinnedDependenciesCommand() *cobra.Command {
	var root string
	var check bool
	command := &cobra.Command{Use: "deps", Short: "Apply " + dependencies.File, RunE: missingCommand}
	sync := &cobra.Command{Use: "sync", Short: "Write pinned versions into their consumers", Args: cobra.NoArgs, RunE: func(command *cobra.Command, _ []string) error {
		if check {
			return dependencies.Check(root)
		}
		changed, err := dependencies.Sync(command.Context(), root, synchronization(command))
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

func newUpgradeCommand() *cobra.Command {
	var root string
	var major, dryRun bool
	command := &cobra.Command{Use: "upgrade [SECTION|SECTION.NAME]...", Short: "Move " + dependencies.File + " and its consumers to the newest upstream versions", RunE: func(command *cobra.Command, selected []string) error {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.ResponseHeaderTimeout = upstreamResponseTimeout
		changes, err := dependencies.Upgrade(command.Context(), root, dependencies.UpgradeOptions{
			Options: synchronization(command), Client: &http.Client{Transport: transport}, Only: selected, Major: major, DryRun: dryRun,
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
	change.Available = colors.Paint(terminal.Yellow, change.Available)
	return change
}
