// Package app carries out the commands.
package app

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umpty/layerdust/internal/command"
	"github.com/umpty/layerdust/internal/engine"
	"github.com/umpty/layerdust/internal/plain"
	"github.com/umpty/layerdust/internal/plan"
	"github.com/umpty/layerdust/internal/report"
	"github.com/umpty/layerdust/internal/stock"
	"github.com/umpty/layerdust/internal/verdict"
)

const (
	asks      = 4
	nearLimit = 64_000_000
	farLimit  = 1_000_000
)

var (
	// ErrNobody says that a question cannot be answered.
	ErrNobody = errors.New("nobody can answer whether to remove, use --yes or --dry-run")
	// ErrStayed says that something that was to go is still there.
	ErrStayed = errors.New("not everything is gone")

	errNotFound = errors.New("there is no image, container or volume")
	errRefused  = errors.New("nothing was removed")
)

// Surroundings are what the program runs in.
type Surroundings struct {
	// Settings find the daemon.
	Settings engine.Settings
	// Input is where an answer comes from.
	Input io.Reader
	// Output gets the results.
	Output io.Writer
	// Errors gets questions, progress and faults.
	Errors io.Writer
	// Asks tells whether somebody can answer.
	Asks bool
	// Watched tells whether somebody sees Errors on a terminal.
	Watched bool
	// Now is the clock.
	Now func() time.Time
}

// Run carries out one command that needs a daemon.
func Run(ctx context.Context, input *command.Input, around *Surroundings) error {
	if input.Command == command.Clean && !input.Yes && !input.DryRun && !around.Asks {
		return ErrNobody
	}

	job, err := prepare(ctx, input, around)
	if err != nil {
		return err
	}

	switch input.Command {
	case command.List:
		return job.list(ctx)
	case command.Why:
		return job.why(ctx)
	case command.Clean:
		return job.clean(ctx)
	case command.Overview, command.Completions, command.Man, command.Help, command.Version:
	}

	return job.overview()
}

func prepare(ctx context.Context, input *command.Input, around *Surroundings) (*job, error) {
	settings := around.Settings
	settings.Host, settings.Context = input.Host, input.Context

	endpoint, err := settings.Resolve()
	if err != nil {
		return nil, fmt.Errorf("find the daemon: %w", err)
	}

	daemon, err := engine.Open(ctx, endpoint)
	if err != nil {
		return nil, err //nolint:wrapcheck // it names the daemon already
	}

	limit := input.LogLimit
	if limit == command.NoLimitGiven {
		limit = nearLimit
		if endpoint.Far() {
			limit = farLimit
		}
	}

	progress := newProgress(around)

	taken, err := stock.Take(ctx, daemon, stock.Options{
		LogLimit: limit, Since: input.ImageAge, Progress: progress.step,
	})

	progress.end()

	if err != nil {
		return nil, err //nolint:wrapcheck // it says already what was tried
	}

	rules := verdict.Rules{ImageAge: input.ImageAge, CacheAge: input.CacheAge}
	view := &report.View{
		Daemon: daemon, Stock: taken, Found: verdict.Judge(taken, rules), Options: options(input, endpoint),
	}

	view.Unneeded, err = plan.Make(taken, view.Found, rules, &plan.Selection{})
	if err != nil {
		return nil, fmt.Errorf("make a plan: %w", err)
	}

	return &job{input: input, around: around, view: view, rules: rules, progress: progress}, nil
}

// options are what has to stand in a command that is printed, so that it reaches the same daemon.
func options(input *command.Input, endpoint engine.Endpoint) string {
	switch {
	case input.Host != "":
		return " --host " + plain.Quote(endpoint.Address)
	case input.Context != "":
		return " --context " + plain.Quote(input.Context)
	default:
		return ""
	}
}

type job struct {
	input    *command.Input
	around   *Surroundings
	view     *report.View
	rules    verdict.Rules
	progress *progress
}

func (j *job) print(text string, err error) error {
	if err != nil {
		return err
	}

	if _, err := io.WriteString(j.around.Output, text); err != nil {
		return fmt.Errorf("write the output: %w", err)
	}

	return nil
}

func (j *job) overview() error {
	if j.input.JSON {
		return j.print(j.view.OverviewJSON())
	}

	return j.print(j.view.Overview(), nil)
}

func (j *job) list(ctx context.Context) error {
	if j.input.AskRegistry {
		if err := j.askRegistry(ctx, j.view.Stock.Images); err != nil {
			return err
		}
	}

	kinds := map[string]stock.Kind{
		"images": stock.KindImage, "containers": stock.KindContainer, "volumes": stock.KindVolume, "cache": stock.KindRecord,
	}
	entries := j.view.Entries(kinds[j.input.Argument])

	if j.input.JSON {
		return j.print(j.view.ListJSON(entries))
	}

	return j.print(j.view.List(entries), nil)
}

func (j *job) why(ctx context.Context) error {
	if len(j.view.Find(j.input.Argument)) == 0 {
		return fmt.Errorf("%w %s", errNotFound, plain.Text(j.input.Argument))
	}

	if j.input.AskRegistry {
		if err := j.askRegistry(ctx, j.view.Stock.FindImages(j.input.Argument)); err != nil {
			return err
		}
	}

	entries := j.view.Find(j.input.Argument)

	if j.input.JSON {
		return j.print(j.view.ListJSON(entries))
	}

	return j.print(j.view.Why(entries), nil)
}

// askRegistry asks whether the images that nothing uses can be pulled again.
func (j *job) askRegistry(ctx context.Context, images []*stock.Image) error {
	images = slices.DeleteFunc(slices.Clone(images), func(image *stock.Image) bool {
		return j.view.Found[stock.Key{Kind: stock.KindImage, ID: image.ID}].Verdict != verdict.ByName
	})

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	var (
		lock  sync.Mutex
		group sync.WaitGroup
	)

	j.view.Registry = make(map[string]plan.Answer, len(images))
	next := make(chan *stock.Image)

	for range min(asks, len(images)) {
		group.Go(func() {
			for image := range next {
				answer, err := plan.AskRegistry(ctx, j.view.Daemon, image)
				if err != nil {
					cancel(err)

					continue
				}

				lock.Lock()
				j.view.Registry[image.ID] = answer
				j.progress.step("registries", len(j.view.Registry), len(images))
				lock.Unlock()
			}
		})
	}

	for _, image := range images {
		select {
		case next <- image:
		case <-ctx.Done():
		}
	}

	close(next)
	group.Wait()
	j.progress.end()

	if ctx.Err() != nil {
		return context.Cause(ctx) //nolint:wrapcheck // it says already what was tried
	}

	return nil
}

func (j *job) clean(ctx context.Context) error {
	planned, err := j.plan(ctx)
	if err != nil {
		return err
	}

	planned.Options = j.view.Options

	if j.input.DryRun {
		return j.show(planned)
	}

	if len(planned.Items) > 0 {
		if err := j.agree(ctx, planned); err != nil {
			return err
		}

		return j.remove(ctx, planned)
	}

	return errors.Join(j.show(planned), planned.Tidy(ctx, j.view.Daemon, j.view.Stock.Images))
}

// agree shows the plan, and asks unless the answer was given already.
func (j *job) agree(ctx context.Context, planned *plan.Plan) error {
	switch {
	case !j.input.Yes:
		return j.ask(ctx, planned)
	case j.input.JSON, j.input.Quiet:
		return nil
	default:
		return j.show(planned)
	}
}

func (j *job) plan(ctx context.Context) (*plan.Plan, error) {
	selection := &plan.Selection{
		Images: j.input.Images, Containers: j.input.Containers, Volumes: j.input.Volumes, Cache: j.input.Cache,
	}

	if j.input.Pullable {
		if err := j.askRegistry(ctx, j.view.Stock.Images); err != nil {
			return nil, err
		}

		for _, image := range j.view.Stock.Images {
			if j.view.Registry[image.ID] == plan.Same {
				selection.Pullable = append(selection.Pullable, image.ID)
			}
		}
	}

	if selection.Empty() {
		if j.input.Pullable {
			return &plan.Plan{}, nil
		}

		return j.view.Unneeded, nil
	}

	return plan.Make(j.view.Stock, j.view.Found, j.rules, selection) //nolint:wrapcheck // it names what cannot go
}

func (j *job) show(planned *plan.Plan) error {
	if j.input.JSON {
		return j.print(j.view.PlanJSON(planned, nil))
	}

	if j.input.Quiet && !j.input.DryRun {
		return nil
	}

	return j.print(j.view.Plan(planned), nil)
}

func (j *job) ask(ctx context.Context, planned *plan.Plan) error {
	if _, err := io.WriteString(j.around.Errors, j.view.Plan(planned)+"\nRemove? [y/N] "); err != nil {
		return fmt.Errorf("ask: %w", err)
	}

	answers := make(chan string, 1)

	go func() {
		line, err := bufio.NewReader(j.around.Input).ReadString('\n')
		if err != nil {
			line = ""
		}

		answers <- strings.ToLower(strings.TrimSpace(line))
	}()

	select {
	case answer := <-answers:
		if answer != "y" && answer != "yes" {
			return errRefused
		}

		return nil
	case <-ctx.Done():
		return fmt.Errorf("stopped: %w", context.Cause(ctx))
	}
}

func (j *job) remove(ctx context.Context, planned *plan.Plan) error {
	var results []plan.Result

	stayed := false
	untidy := planned.Tidy(ctx, j.view.Daemon, j.view.Stock.Images)
	stopped := planned.Run(ctx, j.view.Daemon, func(result plan.Result) {
		results = append(results, result)
		stayed = stayed || result.Kept != nil

		j.tell(result)
	})

	if err := j.summary(planned, results); err != nil {
		return errors.Join(err, stopped)
	}

	if stopped != nil || untidy != nil {
		return errors.Join(stopped, untidy)
	}

	if stayed {
		return ErrStayed
	}

	return nil
}

// tell says at once what did not go as planned.
func (j *job) tell(result plan.Result) {
	switch {
	case j.input.JSON:
	case result.Kept != nil:
		j.around.say(fmt.Sprintf("layerdust: %s stays: %s\n", named(result.Item), plain.Lines(result.Kept.Error())))
	case result.Already && !j.input.Quiet:
		j.around.say(fmt.Sprintf("layerdust: %s was gone already\n", named(result.Item)))
	}
}

func (j *job) summary(planned *plan.Plan, results []plan.Result) error {
	switch {
	case j.input.JSON:
		return j.print(j.view.PlanJSON(planned, results))
	case j.input.Quiet:
		return nil
	default:
		return j.print(j.view.Result(planned, results), nil)
	}
}

func named(item *plan.Item) string {
	if item.Key.Kind == stock.KindRecord {
		return "part of the build cache"
	}

	return "the " + string(item.Key.Kind) + " " + plain.Text(item.Title)
}

// say tells something that the result does not depend on. When nobody can be told, the exit code still says it.
func (s *Surroundings) say(text string) {
	//nolint:errcheck // see above
	_, _ = io.WriteString(s.Errors, text)
}

// progress shows how far the reading is, on a terminal and only when it takes long.
type progress struct {
	around *Surroundings
	lock   sync.Mutex
	begin  time.Time
	last   time.Time
	shown  bool
}

func newProgress(around *Surroundings) *progress {
	return &progress{around: around, begin: around.Now()}
}

func (p *progress) step(what string, done, total int) {
	const patience, pace = 500 * time.Millisecond, 100 * time.Millisecond

	p.lock.Lock()
	defer p.lock.Unlock()

	now := p.around.Now()
	if !p.around.Watched || total > 0 && (now.Sub(p.begin) < patience || now.Sub(p.last) < pace) {
		return
	}

	p.last, p.shown = now, true

	text := "\r\x1b[Kreading " + what
	if total > 0 {
		text += fmt.Sprintf(" %d of %d", done, total)
	}

	p.around.say(text)
}

func (p *progress) end() {
	p.lock.Lock()
	defer p.lock.Unlock()

	if p.shown {
		p.around.say("\r\x1b[K")
		p.shown = false
	}
}
