package cli

import (
	"bytes"
	"io"
	"regexp"
	"strings"

	"github.com/fredrir/infra/internal/terminal"
	"github.com/spf13/cobra"
)

var (
	helpHeading = regexp.MustCompile(`^(Usage|Aliases|Examples|Available Commands|Flags|Global Flags):$`)
	helpCommand = regexp.MustCompile(`\S+`)
	helpFlag    = regexp.MustCompile(`(-\w, )?--[\w-]+`)
	helpDefault = regexp.MustCompile(`\(default .*\)$`)
)

func colorHelp(root *cobra.Command) {
	render := root.HelpFunc()
	root.SetHelpFunc(func(command *cobra.Command, args []string) {
		out := command.OutOrStdout()
		var plain bytes.Buffer
		command.SetOut(&plain)
		render(command, args)
		command.SetOut(out)
		_, _ = io.WriteString(out, styleHelp(terminal.For(out), plain.String()))
	})
}

func styleHelp(colors terminal.Palette, help string) string {
	paint := func(style terminal.Style, pattern *regexp.Regexp, line string) string {
		match := pattern.FindStringIndex(line)
		if match == nil {
			return line
		}
		return line[:match[0]] + colors.Paint(style, line[match[0]:match[1]]) + line[match[1]:]
	}
	lines := strings.Split(help, "\n")
	section := ""
	for index, line := range lines {
		switch {
		case helpHeading.MatchString(line):
			section = line
			lines[index] = colors.Paint(terminal.Bold, line)
		case line == "":
			section = ""
		case section == "Available Commands:":
			lines[index] = paint(terminal.Cyan, helpCommand, line)
		case strings.HasSuffix(section, "Flags:"):
			lines[index] = paint(terminal.Cyan, helpFlag, paint(terminal.Dim, helpDefault, line))
		}
	}
	return strings.Join(lines, "\n")
}
