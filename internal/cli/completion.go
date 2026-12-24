package cli

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/fredrir/infra/internal/ci"
	"github.com/fredrir/infra/internal/dependencies"
	"github.com/fredrir/infra/internal/dev"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var directoryFlag = regexp.MustCompile(`(^|-)(root|dir|directory)$`)

var argumentCompletions = map[string]cobra.CompletionFunc{
	"SUITE":                choices(dev.SuiteNames()...),
	"SCENARIO":             fromRepository(dev.ScenarioNames),
	"NODE":                 fromRepository(dev.HostNames),
	"PLAYBOOK":             fromRepository(dev.Playbooks),
	"SECTION|SECTION.NAME": fromRepository(dependencyNames),
	"TOOL":                 choices(slices.Sorted(maps.Keys(ci.ToolAssets))...),
	"ROOT":                 directories,
	"DIRECTORY":            directories,
	"DIST":                 directories,
	"DESTINATION":          directories,
	"SITE":                 directories,
	"CHANNELS":             directories,
	"IMAGE":                cobra.NoFileCompletions,
	"PROJECT":              cobra.NoFileCompletions,
	"REPOSITORY":           cobra.NoFileCompletions,
	"RUN_ID":               cobra.NoFileCompletions,
	"URL":                  cobra.NoFileCompletions,
}

func registerCompletions(command *cobra.Command) {
	for _, child := range command.Commands() {
		registerCompletions(child)
	}
	if command.ValidArgsFunction == nil {
		command.ValidArgsFunction = completeUsage
	}
	for _, flags := range []*pflag.FlagSet{command.Flags(), command.PersistentFlags()} {
		flags.VisitAll(func(flag *pflag.Flag) {
			switch {
			case flag.Value.Type() != "string":
				_ = command.RegisterFlagCompletionFunc(flag.Name, cobra.NoFileCompletions)
			case directoryFlag.MatchString(flag.Name):
				_ = flags.SetAnnotation(flag.Name, cobra.BashCompSubdirsInDir, []string{})
			}
		})
	}
}

func completeUsage(command *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	usage, _, passthrough := strings.Cut(command.Use, "--")
	placeholders := strings.Fields(strings.TrimRight(usage, " ["))[1:]
	index := len(args)
	if last := len(placeholders) - 1; index > last && last >= 0 && strings.Contains(placeholders[last], "...") {
		index = last
	}
	if index >= len(placeholders) {
		if passthrough {
			return nil, cobra.ShellCompDirectiveDefault
		}
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	name := strings.Trim(placeholders[index], "[].")
	complete := argumentCompletions[name]
	if complete == nil {
		if !strings.Contains(name, "|") {
			return nil, cobra.ShellCompDirectiveDefault
		}
		complete = choices(strings.Split(name, "|")...)
	}
	completions, directive := complete(command, args, toComplete)
	return slices.DeleteFunc(slices.Clone(completions), func(completion cobra.Completion) bool {
		value, _, _ := strings.Cut(completion, "\t")
		return slices.Contains(args, value)
	}), directive
}

func choices(names ...string) cobra.CompletionFunc {
	return cobra.FixedCompletions(names, cobra.ShellCompDirectiveNoFileComp)
}

func directories(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
	return nil, cobra.ShellCompDirectiveFilterDirs
}

func fromRepository(list func(root string) ([]string, error)) cobra.CompletionFunc {
	return func(command *cobra.Command, _ []string, _ string) ([]cobra.Completion, cobra.ShellCompDirective) {
		names, err := list(command.Flag("root").Value.String())
		if err != nil {
			return nil, cobra.ShellCompDirectiveError
		}
		return names, cobra.ShellCompDirectiveNoFileComp
	}
}

func dependencyNames(root string) ([]string, error) {
	catalog, err := dependencies.Load(root)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, section := range slices.Sorted(maps.Keys(catalog)) {
		names = append(names, section)
		for _, id := range slices.Sorted(maps.Keys(catalog[section])) {
			version, _ := catalog.Value(section, id, "version")
			names = append(names, cobra.CompletionWithDesc(section+"."+id, version))
		}
	}
	return names, nil
}
