// Command layerdust explains what takes the disk space of Docker and removes what is not needed.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/umpty/layerdust/internal/app"
	"github.com/umpty/layerdust/internal/command"
	"github.com/umpty/layerdust/internal/engine"
	"github.com/umpty/layerdust/internal/plain"
)

const (
	exitFailure = 1
	exitUsage   = 2
	exitSignal  = 128
)

func main() {
	os.Exit(run())
}

func run() int {
	input, err := command.Parse(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "layerdust: %v\n%s", err, command.Usage(input.Command))

		return exitUsage
	}

	if text := answer(input); text != "" {
		if _, err := os.Stdout.WriteString(text); err != nil {
			fmt.Fprintf(os.Stderr, "layerdust: %v\n", err)

			return exitFailure
		}

		return 0
	}

	return work(input)
}

// answer is the text of a command that needs no daemon.
func answer(input *command.Input) string {
	switch input.Command {
	case command.Help:
		return command.Describe(command.Name(input.Argument))
	case command.Version:
		return "layerdust " + version() + "\n"
	case command.Man:
		return command.Manual()
	case command.Completions:
		return command.Script(input.Argument)
	case command.Overview, command.List, command.Why, command.Clean:
	}

	return ""
}

func work(input *command.Input) int {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)

	go func() {
		for caught := range signals {
			cancel(stopped{caught})
		}
	}()

	err = app.Run(ctx, input, &app.Surroundings{
		Settings: engine.Settings{Home: home, Variable: os.Getenv},
		Input:    os.Stdin, Output: os.Stdout, Errors: os.Stderr,
		Asks: terminal(os.Stdin) && terminal(os.Stderr), Watched: terminal(os.Stderr), Now: time.Now,
	})
	if err == nil {
		return 0
	}

	if stop, ok := errors.AsType[stopped](context.Cause(ctx)); ok {
		return stop.code()
	}

	fmt.Fprintf(os.Stderr, "layerdust: %s\n", plain.Lines(err.Error()))

	if errors.Is(err, app.ErrNobody) {
		return exitUsage
	}

	return exitFailure
}

type stopped struct{ signal os.Signal }

// Error names the signal.
func (s stopped) Error() string { return s.signal.String() }

func (s stopped) code() int {
	if number, known := s.signal.(syscall.Signal); known {
		return exitSignal + int(number)
	}

	return exitFailure
}

// terminal tells whether somebody can type or read there. The null device is a device too, but nobody is behind it.
func terminal(file *os.File) bool {
	about, err := file.Stat()
	if err != nil || about.Mode()&os.ModeCharDevice == 0 {
		return false
	}

	null, err := os.Stat(os.DevNull)

	return err != nil || !os.SameFile(about, null)
}

// version returns the tag the program was built from.
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}

	return info.Main.Version
}
