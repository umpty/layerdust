package command_test

import (
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umpty/layerdust/internal/command"
)

const volumes = "volumes"

func defaults(name command.Name) command.Input {
	return command.Input{Command: name, ImageAge: 24 * time.Hour, CacheAge: 7 * 24 * time.Hour, LogLimit: command.NoLimitGiven}
}

func with(name command.Name, change func(input *command.Input)) command.Input {
	input := defaults(name)
	change(&input)

	return input
}

func TestReadsArguments(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		arguments string
		want      command.Input
	}{
		{"", defaults(command.Overview)},
		{"list", defaults(command.List)},
		{"--host tcp://a list volumes --json", with(command.List, func(input *command.Input) {
			input.Host, input.Argument, input.JSON = "tcp://a", volumes, true
		})},
		{"why --context=dev -- --odd", with(command.Why, func(input *command.Input) {
			input.Context, input.Argument = "dev", "--odd"
		})},
		{"clean -n -y -q --image a --image=b --volume c --container d --pullable --cache", with(command.Clean, func(input *command.Input) {
			input.DryRun, input.Yes, input.Quiet, input.Pullable, input.Cache = true, true, true, true, true
			input.Images, input.Volumes, input.Containers = []string{"a", "b"}, []string{"c"}, []string{"d"}
		})},
		{"clean --cache-age 0 --image-age 90m --log-limit 2G", with(command.Clean, func(input *command.Input) {
			input.CacheAge, input.ImageAge, input.LogLimit = 0, 90*time.Minute, 2e9
		})},
		{"clean --cache-age 30d", with(command.Clean, func(input *command.Input) { input.CacheAge = 30 * 24 * time.Hour })},
		{"--help", command.Input{Command: command.Help}},
		{"clean --help", command.Input{Command: command.Help, Argument: string(command.Clean)}},
		{"help why", with(command.Help, func(input *command.Input) { input.Argument = string(command.Why) })},
		{"help why -h", command.Input{Command: command.Help, Argument: string(command.Why)}},
		{"nonsense --help", command.Input{Command: command.Help}},
		{"--nonsense -h", command.Input{Command: command.Help}},
		{"list --version", command.Input{Command: command.Version}},
		{"man", defaults(command.Man)},
	} {
		got, err := command.Parse(strings.Fields(test.arguments))
		if err != nil || !reflect.DeepEqual(*got, test.want) {
			t.Errorf("%q: %+v, %v, want %+v", test.arguments, got, err, test.want)
		}
	}
}

func TestRefusesWrongArguments(t *testing.T) {
	t.Parallel()

	for arguments, want := range map[string]string{
		"lst":                         `unknown command "lst", did you mean list?`,
		"xyzzy":                       `unknown command "xyzzy"`,
		"--jsn":                       `unknown option "--jsn", did you mean --json?`,
		"--dry-run":                   "--dry-run does not belong to this command",
		"list --yes":                  "--yes does not belong to this command",
		"clean --yes=1":               "--yes takes no value",
		"clean --image":               "--image needs a value",
		"clean --image=":              "--image needs a value",
		"clean node:22":               `unexpected argument "node:22"`,
		"list a b":                    `unexpected argument "b"`,
		"list volume":                 `give images, containers, volumes or cache: "volume", did you mean volumes?`,
		"why":                         "the name of what to explain is missing",
		"completions":                 `give bash, zsh or fish: ""`,
		"completions csh":             `give bash, zsh or fish: "csh"`,
		"help xclean":                 `unknown command: "xclean", did you mean clean?`,
		"clean --cache-age -1h":       `--cache-age: "-1h" is not a time`,
		"clean --cache-age 1w":        `--cache-age: "1w" is not a time`,
		"clean --cache-age 99999999d": "is not a time",
		"--log-limit 1.5M":            `--log-limit: "1.5M" is not a size`,
		"--log-limit 99999999999999G": "is not a size",
		"--host a --context b":        "--host and --context cannot be used together",
		"--hos":                       "did you mean --host?",
	} {
		if _, err := command.Parse(strings.Fields(arguments)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %s", arguments, err, want)
		}
	}
}

func every() []command.Name {
	return []command.Name{
		command.List, command.Why, command.Clean, command.Completions, command.Man, command.Help,
	}
}

func TestDescribesEverythingEverywhere(t *testing.T) {
	t.Parallel()

	const widest = 120

	manual := command.Manual()

	for _, name := range append(every(), "") {
		text := command.Describe(name)
		for _, want := range []string{"usage: layerdust", "Example: layerdust", "Exit codes: 0", "-h, --help"} {
			if !strings.Contains(text, want) {
				t.Errorf("help of %q lacks %q", name, want)
			}
		}

		for line := range strings.SplitSeq(text, "\n") {
			if len(line) > widest {
				t.Errorf("help of %q has a line of %d letters", name, len(line))
			}
		}

		for _, option := range described(text) {
			if !strings.Contains(manual, strings.ReplaceAll(option, "-", `\-`)) {
				t.Errorf("the manual lacks %s", option)
			}
		}

		if !strings.Contains(manual, ".B "+string(name)) {
			t.Errorf("the manual lacks %s", name)
		}
	}
}

// described lists the options in a help text that belong to a command.
func described(text string) []string {
	var options []string

	for word := range strings.FieldsSeq(text) {
		word = strings.Trim(word, ",.")
		if strings.HasPrefix(word, "--") && word != "--help" && word != "--version" {
			options = append(options, word)
		}
	}

	return options
}

func TestGivesExamplesThatWork(t *testing.T) {
	t.Parallel()

	for _, name := range append(every(), "") {
		_, example, _ := strings.Cut(command.Describe(name), "Example: layerdust")
		example, _, _ = strings.Cut(example, ">")

		if _, err := command.Parse(strings.Fields(example)); err != nil {
			t.Errorf("the example of %q: %v", name, err)
		}
	}
}

func TestCompletesInAShell(t *testing.T) {
	t.Parallel()

	for _, shell := range []string{"bash", "zsh", "fish"} {
		script := command.Script(shell)
		for _, want := range []string{"clean", "ask-registry", volumes} {
			if !strings.Contains(script, want) {
				t.Errorf("%s lacks %s", shell, want)
			}
		}
	}

	for line, want := range map[string][]string{
		"layerdust cl": {"clean"}, "layerdust list vol": {volumes}, "layerdust clean --dr": {"--dry-run"},
		"layerdust --host x why --ask": {"--ask-registry"}, "layerdust list --dry": nil,
	} {
		words := strings.Fields(line)
		script := command.Script("bash") + "COMP_WORDS=(" + line + "); COMP_CWORD=" +
			strconv.Itoa(len(words)-1) + "; _layerdust; echo \"${COMPREPLY[*]}\""

		output, err := exec.CommandContext(t.Context(), "bash", "-c", script).Output()
		if err != nil || !slices.Equal(strings.Fields(string(output)), want) {
			t.Errorf("%s: %q, %v, want %q", line, output, err, want)
		}
	}
}

func FuzzParseGivesACommandOrAnError(f *testing.F) {
	f.Add("clean --image=a --cache-age 3d -- x")
	f.Add("--log-limit 9G list -q --")

	f.Fuzz(func(t *testing.T, line string) {
		input, err := command.Parse(strings.Fields(line))
		if input == nil || err == nil && command.Usage(input.Command) == "" {
			t.Errorf("%q: %+v, %v", line, input, err)
		}
	})
}
