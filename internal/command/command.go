// Package command knows the commands and options of the program: it reads them and describes them.
package command

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// NoLimitGiven leaves it to the program how much of a log to read.
const NoLimitGiven = -1

// Name is a command of the program.
type Name string

const (
	// Overview says what takes the space. It is what the program does without a command.
	Overview Name = "overview"
	// List lists every object.
	List Name = "list"
	// Why explains one object.
	Why Name = "why"
	// Clean removes.
	Clean Name = "clean"
	// Completions prints a completion script.
	Completions Name = "completions"
	// Man prints the manual page.
	Man Name = "man"
	// Help prints a description.
	Help Name = "help"
	// Version prints the version.
	Version Name = "version"
)

const (
	images     = "images"
	containers = "containers"
	volumes    = "volumes"
	cache      = "cache"
	bash       = "bash"
	zsh        = "zsh"
	fish       = "fish"
	named      = "name"
	length     = "time"
)

const (
	defaultImageAge = 24 * time.Hour
	defaultCacheAge = 7 * 24 * time.Hour
)

var (
	errOption    = errors.New("unknown option")
	errCommand   = errors.New("unknown command")
	errValue     = errors.New("needs a value")
	errNoValue   = errors.New("takes no value")
	errElsewhere = errors.New("does not belong to this command")
	errArgument  = errors.New("unexpected argument")
	errMissing   = errors.New("is missing")
	errDuration  = errors.New("is not a time such as 12h or 7d")
	errSize      = errors.New("is not a size such as 64M or 2G")
	errKind      = errors.New("give images, containers, volumes or cache")
	errShell     = errors.New("give bash, zsh or fish")
	errTogether  = errors.New("cannot be used together")
)

// Input is what the user asks for.
type Input struct {
	// Command is what to do.
	Command Name
	// Argument is the one thing it is about, or nothing.
	Argument string
	// Host is the address of the daemon.
	Host string
	// Context is the name of a docker context.
	Context string
	// JSON asks for output for programs.
	JSON bool
	// LogLimit is how much of each log is read, or NoLimitGiven.
	LogLimit int64
	// AskRegistry asks whether images can be pulled again.
	AskRegistry bool
	// DryRun removes nothing.
	DryRun bool
	// Yes answers the question.
	Yes bool
	// Quiet leaves out what went well.
	Quiet bool
	// Pullable takes the unused images that a registry still has.
	Pullable bool
	// Cache takes the build cache that is not needed.
	Cache bool
	// Images are to be removed.
	Images []string
	// Containers are to be removed.
	Containers []string
	// Volumes are to be removed.
	Volumes []string
	// ImageAge is how old an image without a name has to be.
	ImageAge time.Duration
	// CacheAge is how long build cache has to be unused.
	CacheAge time.Duration
}

type option struct {
	long     string
	short    string
	value    string
	about    string
	commands []Name
	set      func(input *Input, value string) error
}

type description struct {
	name     Name
	argument string
	about    string
}

func commands() []description {
	return []description{
		{List, "[images|containers|volumes|cache]", "list everything with its size, its project and what may happen to it"},
		{Why, "<name>", "explain one image, container or volume"},
		{Clean, "", "show what is certainly not needed, ask, and remove it"},
		{Completions, "<bash|zsh|fish>", "print a completion script"},
		{Man, "", "print the manual page"},
		{Help, "[command]", "describe a command"},
	}
}

func options() []option {
	reading := []Name{Overview, List, Why, Clean}

	return []option{
		{
			"host", "", "address", "the daemon, as unix://, tcp:// or ssh:// (default: the one docker uses)", reading,
			text(func(input *Input) *string { return &input.Host }),
		},
		{
			"context", "", named, "the docker context to use", reading,
			text(func(input *Input) *string { return &input.Context }),
		},
		{"json", "", "", "print one JSON document", reading, on(func(input *Input) *bool { return &input.JSON })},
		{"log-limit", "", "size", "read at most this much of each log (default 64M, 1M over a network)", reading, setLogLimit},
		{
			"ask-registry", "", "", "ask the registries whether unused images can be pulled again",
			[]Name{List, Why},
			on(func(input *Input) *bool { return &input.AskRegistry }),
		},
		{
			"dry-run", "n", "", "show the plan and remove nothing",
			[]Name{Clean},
			on(func(input *Input) *bool { return &input.DryRun }),
		},
		{"yes", "y", "", "remove without asking", []Name{Clean}, on(func(input *Input) *bool { return &input.Yes })},
		{
			"quiet", "q", "", "print only what stayed and why",
			[]Name{Clean},
			on(func(input *Input) *bool { return &input.Quiet }),
		},
		{
			"image", "", named, "remove this image instead, can be repeated",
			[]Name{Clean},
			more(func(input *Input) *[]string { return &input.Images }),
		},
		{
			"container", "", named, "remove this stopped container instead, can be repeated",
			[]Name{Clean},
			more(func(input *Input) *[]string { return &input.Containers }),
		},
		{
			"volume", "", named, "remove this volume and its data instead, can be repeated",
			[]Name{Clean},
			more(func(input *Input) *[]string { return &input.Volumes }),
		},
		{
			"pullable", "", "", "remove the unused images that their registry still gives under the same names instead",
			[]Name{Clean},
			on(func(input *Input) *bool { return &input.Pullable }),
		},
		{
			cache, "", "", "remove only the build cache that is not needed, or that too",
			[]Name{Clean},
			on(func(input *Input) *bool { return &input.Cache }),
		},
		{
			"image-age", "", length, "leave images without a name that are younger (default 24h)",
			[]Name{Clean, List, Why, Overview},
			age(func(input *Input) *time.Duration { return &input.ImageAge }),
		},
		{
			"cache-age", "", length, "leave build cache that was used within this time (default 7d)",
			[]Name{Clean, List, Why, Overview},
			age(func(input *Input) *time.Duration { return &input.CacheAge }),
		},
	}
}

func text(field func(*Input) *string) func(*Input, string) error {
	return func(input *Input, value string) error {
		*field(input) = value

		return nil
	}
}

func on(field func(*Input) *bool) func(*Input, string) error {
	return func(input *Input, _ string) error {
		*field(input) = true

		return nil
	}
}

func more(field func(*Input) *[]string) func(*Input, string) error {
	return func(input *Input, value string) error {
		*field(input) = append(*field(input), value)

		return nil
	}
}

func age(field func(*Input) *time.Duration) func(*Input, string) error {
	return func(input *Input, value string) error {
		age, err := parseAge(value)
		if err != nil {
			return err
		}

		*field(input) = age

		return nil
	}
}

func parseAge(value string) (time.Duration, error) {
	const day = 24 * time.Hour

	if digits, isDays := strings.CutSuffix(value, "d"); isDays {
		days, err := strconv.ParseUint(digits, 10, 16)
		if err != nil {
			return 0, fmt.Errorf("%q %w", value, errDuration)
		}

		return time.Duration(days) * day, nil
	}

	age, err := time.ParseDuration(value)
	if err != nil || age < 0 {
		return 0, fmt.Errorf("%q %w", value, errDuration)
	}

	return age, nil
}

func setLogLimit(input *Input, value string) error {
	const most = 1 << 50

	factor := int64(1)
	digits := value

	for _, unit := range []struct {
		letter string
		factor int64
	}{{"K", 1e3}, {"M", 1e6}, {"G", 1e9}} {
		if cut, found := strings.CutSuffix(strings.ToUpper(value), unit.letter); found {
			digits, factor = cut, unit.factor
		}
	}

	number, err := strconv.ParseUint(digits, 10, 63)
	if err != nil || number > uint64(most/factor) { //nolint:gosec // both are positive
		return fmt.Errorf("%q %w", value, errSize)
	}

	input.LogLimit = int64(number) * factor

	return nil
}

// Parse reads the arguments of the program.
func Parse(arguments []string) (*Input, error) {
	input := &Input{Command: Overview, ImageAge: defaultImageAge, CacheAge: defaultCacheAge, LogLimit: NoLimitGiven}

	given, err := split(arguments)
	words := input.command(given)

	if err != nil {
		return input, err
	}

	switch {
	case input.Command != Overview && !known(input.Command):
		return input, fmt.Errorf("%w %q%s", errCommand, input.Command, closest(string(input.Command), names()))
	case given.help:
		return &Input{Command: Help, Argument: helped(input.Command, words)}, nil
	case given.version:
		return &Input{Command: Version}, nil
	}

	if err := input.set(given.options); err != nil {
		return input, err
	}

	if err := input.finish(words); err != nil {
		return input, err
	}

	return input, nil
}

// command takes the first word for the command, and returns the others.
func (i *Input) command(given *given) []string {
	if len(given.words) == 0 || given.help && !known(Name(given.words[0])) {
		return given.words
	}

	i.Command = Name(given.words[0])

	return given.words[1:]
}

func (i *Input) set(options []givenOption) error {
	for _, one := range options {
		if !slices.Contains(one.option.commands, i.Command) {
			return fmt.Errorf("--%s %w", one.option.long, errElsewhere)
		}

		if err := one.option.set(i, one.value); err != nil {
			return fmt.Errorf("--%s: %w", one.option.long, err)
		}
	}

	if i.Host != "" && i.Context != "" {
		return fmt.Errorf("--host and --context %w", errTogether)
	}

	return nil
}

func helped(command Name, words []string) string {
	if command == Help && len(words) > 0 {
		return words[0]
	}

	if command == Overview || command == Help {
		return ""
	}

	return string(command)
}

func known(name Name) bool {
	return slices.ContainsFunc(commands(), func(one description) bool { return one.name == name })
}

func names() []string {
	all := make([]string, 0, len(commands()))
	for _, one := range commands() {
		all = append(all, string(one.name))
	}

	return all
}

// finish takes the word that belongs to the command.
func (i *Input) finish(words []string) error {
	if len(words) > 0 && slices.Contains([]Name{List, Why, Completions, Help}, i.Command) {
		i.Argument = words[0]
		words = words[1:]
	}

	if len(words) > 0 {
		return fmt.Errorf("%w %q", errArgument, words[0])
	}

	if i.Command == Why && i.Argument == "" {
		return fmt.Errorf("the name of what to explain %w", errMissing)
	}

	allowed := values(i.Command)
	if i.Command == Why || slices.Contains(allowed, i.Argument) || i.Argument == "" && i.Command != Completions {
		return nil
	}

	return fmt.Errorf("%w: %q%s", misunderstood(i.Command), i.Argument, closest(i.Argument, allowed))
}

func misunderstood(name Name) error {
	switch name {
	case Completions:
		return errShell
	case List:
		return errKind
	case Overview, Why, Clean, Man, Version, Help:
	}

	return errCommand
}

type givenOption struct {
	option *option
	value  string
}

type given struct {
	words   []string
	options []givenOption
	help    bool
	version bool
}

// split parts the arguments into words and options. Options may stand anywhere before a double dash.
func split(arguments []string) (*given, error) {
	found := &given{}

	arguments, literal := cut(arguments)
	asked := slices.Contains(arguments, "--help") || slices.Contains(arguments, "-h")

	for len(arguments) > 0 {
		argument := arguments[0]
		arguments = arguments[1:]

		switch {
		case len(argument) < 2 || argument[0] != '-':
			found.words = append(found.words, argument)
		case argument == "--help", argument == "-h":
		case argument == "--version":
			found.version = true
		default:
			rest, err := found.option(argument, arguments)

			// A request for help is answered whatever else is wrong.
			if err != nil && !asked {
				return found, err
			}

			arguments = rest
		}
	}

	found.help = asked
	found.words = append(found.words, literal...)

	return found, nil
}

// cut parts the arguments at the double dash that ends the options.
func cut(arguments []string) (before, after []string) {
	if place := slices.Index(arguments, "--"); place >= 0 {
		return arguments[:place], arguments[place+1:]
	}

	return arguments, nil
}

// option reads one option, and its value from the arguments behind it. It returns the arguments that are left.
func (g *given) option(argument string, arguments []string) ([]string, error) {
	name, value, attached := strings.Cut(argument, "=")

	one, err := find(name)
	if err != nil {
		return arguments, err
	}

	if one.value == "" {
		if attached {
			return arguments, fmt.Errorf("--%s %w", one.long, errNoValue)
		}

		g.options = append(g.options, givenOption{one, ""})

		return arguments, nil
	}

	if !attached && len(arguments) > 0 {
		value, arguments = arguments[0], arguments[1:]
	}

	if value == "" {
		return arguments, fmt.Errorf("--%s %w", one.long, errValue)
	}

	g.options = append(g.options, givenOption{one, value})

	return arguments, nil
}

func find(name string) (*option, error) {
	all := []string{"--help", "--version"}

	for _, one := range options() {
		if name == "--"+one.long || one.short != "" && name == "-"+one.short {
			return &one, nil
		}

		all = append(all, "--"+one.long)
	}

	return nil, fmt.Errorf("%w %q%s", errOption, name, closest(name, all))
}

// closest names the one that was probably meant.
func closest(given string, all []string) string {
	const far = 3

	best, distance := "", far

	for _, one := range all {
		if changes := edits(given, one); changes < distance {
			best, distance = one, changes
		}
	}

	if best == "" {
		return ""
	}

	return ", did you mean " + best + "?"
}

// edits counts the letters to change, add or remove to get from one word to the other.
func edits(from, to string) int {
	row := make([]int, len(to)+1)
	for index := range row {
		row[index] = index
	}

	for first := range len(from) {
		diagonal := row[0]
		row[0] = first + 1

		for second := range len(to) {
			change := diagonal
			if from[first] != to[second] {
				change++
			}

			diagonal = row[second+1]
			row[second+1] = min(change, row[second]+1, row[second+1]+1)
		}
	}

	return row[len(to)]
}
