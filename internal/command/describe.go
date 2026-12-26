package command

import (
	"fmt"
	"slices"
	"strings"
)

const (
	program = "layerdust"
	purpose = "Explains what takes the disk space of Docker and removes only what is certainly not needed."
	codes   = "Exit codes: 0 success, 1 failure or something that was to go stayed, 2 wrong usage,\n" +
		"128 plus the number of the signal that stopped it"
)

// Usage is the line that says how a command is called.
func Usage(name Name) string {
	for _, one := range commands() {
		if one.name == name {
			line := "usage: " + program + " " + string(name)
			if len(belongs(name)) > 0 {
				line += " [options]"
			}

			if one.argument != "" {
				line += " " + one.argument
			}

			return line + "\n"
		}
	}

	return "usage: " + program + " [options] [command]\n"
}

func belongs(name Name) []option {
	return slices.DeleteFunc(options(), func(one option) bool { return !slices.Contains(one.commands, name) })
}

func (o *option) spelled() string {
	text := "--" + o.long
	if o.value != "" {
		text += " <" + o.value + ">"
	}

	if o.short != "" {
		return "-" + o.short + ", " + text
	}

	return "    " + text
}

// Describe is the help of one command, or of the program.
func Describe(name Name) string {
	var help strings.Builder

	help.WriteString(Usage(name))

	about := purpose

	for _, one := range commands() {
		if one.name == name {
			about = strings.ToUpper(one.about[:1]) + one.about[1:] + "."
		}
	}

	help.WriteString("\n" + about + "\n")

	if name == "" {
		name = Overview

		help.WriteString("\nWithout a command it says what takes the space, by kind and by project.\n\nCommands:\n")

		for _, one := range commands() {
			fmt.Fprintf(&help, "  %-13s %s\n", one.name, one.about)
		}
	}

	if more := notes(name); more != "" {
		help.WriteString("\n" + more + "\n")
	}

	help.WriteString("\nOptions:\n")

	for _, one := range belongs(name) {
		fmt.Fprintf(&help, "  %-24s %s\n", one.spelled(), one.about)
	}

	fmt.Fprintf(&help, "  %-24s %s\n", "-h, --help", "print this help")
	fmt.Fprintf(&help, "  %-24s %s\n", "    --version", "print the version")
	help.WriteString("\n" + codes + "\n\nExample: " + example(name) + "\n")

	return help.String()
}

func example(name Name) string {
	switch name {
	case List:
		return "layerdust list volumes"
	case Why:
		return "layerdust why node:22"
	case Clean:
		return "layerdust clean --dry-run"
	case Completions:
		return "layerdust completions bash"
	case Man:
		return "layerdust man > layerdust.1"
	case Help:
		return "layerdust help clean"
	case Overview, Version:
	}

	return program
}

func notes(name Name) string {
	switch name {
	case List:
		return "FREES is what comes free when only that object goes. A < means at most: Docker does not tell all of it,\n" +
			"or gives the length of files, which take less when they have holes. A > means more, because not all of a\n" +
			"log was read.\n" +
			"VERDICT is one of:\n" +
			"  not needed  goes with layerdust clean\n" +
			"  by name     may be needed, goes only when it is named\n" +
			"  in use      cannot go now"
	case Clean:
		return "Without --image, --container, --volume, --pullable or --cache it takes images that have no name, no container and\n" +
			"no image made from them, and build cache that was not used for a while. With one of these it takes only\n" +
			"what they name. A volume goes only when it is named. Right before each removal it looks again, and leaves\n" +
			"what came into use. --pullable asks the registries for each name, and leaves an image whose name gives a newer one."
	case Overview, Why, Completions, Man, Help, Version:
	}

	return ""
}

// Manual is the manual page.
func Manual() string {
	var page strings.Builder

	escape := strings.NewReplacer("\\", "\\e", "-", "\\-", "\n.", "\n\\&.").Replace

	page.WriteString(".TH LAYERDUST 1\n.SH NAME\nlayerdust \\- " + escape(strings.ToLower(purpose[:1])+purpose[1:len(purpose)-1]) + "\n")
	page.WriteString(".SH SYNOPSIS\n.B layerdust\n[options] [command]\n.SH DESCRIPTION\n" + escape(purpose) + "\n")
	page.WriteString("Without a command it says what takes the space, by kind and by project.\n.SH COMMANDS\n")

	for _, one := range commands() {
		page.WriteString(".TP\n.B " + escape(strings.TrimSpace(string(one.name)+" "+one.argument)) + "\n" + escape(one.about) + "\n")

		if more := notes(one.name); more != "" {
			page.WriteString(".nf\n" + escape(more) + "\n.fi\n")
		}
	}

	page.WriteString(".SH OPTIONS\n")

	for _, one := range options() {
		where := make([]string, 0, len(one.commands))
		for _, name := range one.commands {
			where = append(where, string(name))
		}

		page.WriteString(".TP\n.B " + escape(strings.TrimSpace(one.spelled())) + "\n" + escape(one.about) + ". For " +
			escape(strings.Join(where, ", ")) + ".\n")
	}

	page.WriteString(".SH EXIT STATUS\n" + escape(strings.TrimPrefix(codes, "Exit codes: ")) + ".\n")
	page.WriteString(".SH ENVIRONMENT\nDOCKER_HOST, DOCKER_CONTEXT, DOCKER_CONFIG, DOCKER_TLS_VERIFY and DOCKER_CERT_PATH mean the same as " +
		"for docker.\n")

	return page.String()
}

// Script is the completion script for a shell.
func Script(shell string) string {
	switch shell {
	case bash:
		return forBash()
	case zsh:
		return "#compdef " + program + "\nautoload -U +X bashcompinit && bashcompinit\n" + forBash()
	default:
		return forFish()
	}
}

func forBash() string {
	var script strings.Builder

	script.WriteString("_layerdust() {\n  local word=${COMP_WORDS[COMP_CWORD]} command=overview one\n")
	script.WriteString("  for one in \"${COMP_WORDS[@]:1:COMP_CWORD-1}\"; do\n    case $one in\n      " +
		strings.Join(names(), " | ") + ") command=$one; break ;;\n    esac\n  done\n  local words\n  case $command in\n")

	for _, name := range append([]string{string(Overview)}, names()...) {
		words := []string{}
		if name == string(Overview) {
			words = append(words, names()...)
		}

		words = append(words, values(Name(name))...)

		for _, one := range belongs(Name(name)) {
			words = append(words, "--"+one.long)
		}

		script.WriteString("    " + name + ") words=\"" + strings.Join(append(words, "--help"), " ") + "\" ;;\n")
	}

	script.WriteString("  esac\n  COMPREPLY=($(compgen -W \"$words\" -- \"$word\"))\n}\ncomplete -F _layerdust layerdust\n")

	return script.String()
}

func values(name Name) []string {
	switch name {
	case List:
		return []string{images, containers, volumes, cache}
	case Completions:
		return []string{bash, zsh, fish}
	case Help:
		return names()
	case Overview, Why, Clean, Man, Version:
	}

	return nil
}

func forFish() string {
	var script strings.Builder

	script.WriteString("complete -c layerdust -f\n")

	for _, one := range commands() {
		script.WriteString("complete -c layerdust -n __fish_use_subcommand -a " + string(one.name) + " -d '" + one.about + "'\n")

		for _, value := range values(one.name) {
			script.WriteString("complete -c layerdust -n '__fish_seen_subcommand_from " + string(one.name) + "' -a " + value + "\n")
		}
	}

	for _, one := range options() {
		line := "complete -c layerdust"
		if !slices.Contains(one.commands, Overview) {
			where := make([]string, 0, len(one.commands))
			for _, name := range one.commands {
				where = append(where, string(name))
			}

			line += " -n '__fish_seen_subcommand_from " + strings.Join(where, " ") + "'"
		}

		line += " -l " + one.long
		if one.short != "" {
			line += " -s " + one.short
		}

		if one.value != "" {
			line += " -x"
		}

		script.WriteString(line + " -d '" + one.about + "'\n")
	}

	return script.String()
}
