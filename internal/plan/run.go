package plan

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/umpty/layerdust/internal/engine"
	"github.com/umpty/layerdust/internal/plain"
	"github.com/umpty/layerdust/internal/stock"
)

var (
	errMoved   = errors.New("the name went to another image after the plan")
	errNewer   = errors.New("the name moved to a newer image at this very moment, and that image is gone: make it again")
	errWent    = errors.New("its other names were gone at this very moment, so the image went with this one")
	errLost    = errors.New("at this very moment it had got another name, and that went with it")
	errRenamed = errors.New("it got or lost a name after the plan")
	errTaken   = errors.New("a container came to use it after the plan")
	errStarted = errors.New("it was started after the plan")
	errChanged = errors.New("it changed after the plan")
	errRemains = errors.New("the daemon said yes, but it is still there")
	errUsed    = errors.New("came into use after the plan")
	errAlready = errors.New("it was gone already")
)

// Result is what became of one item.
type Result struct {
	// Item is what was to go.
	Item *Item
	// Kept is why it is still there, or nothing.
	Kept error
	// Already tells that somebody else removed it first.
	Already bool
	// Records are the pieces of build cache that this run removed.
	Records []string
}

// Run removes what is planned, one item after another, and tells the result of each. Everything is looked at again right
// before it goes. It stops early only when the user stops the program.
func (p *Plan) Run(ctx context.Context, daemon *engine.Daemon, tell func(Result)) error {
	runner := &runner{plan: p, daemon: daemon}

	for _, item := range p.Items {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("stopped: %w", context.Cause(ctx))
		}

		records, err := runner.remove(ctx, item)
		if err != nil && ctx.Err() != nil {
			// What a removal left undone is told, also to somebody who stopped it.
			if !errors.Is(err, context.Canceled) {
				tell(Result{Item: item, Kept: err, Records: records})
			}

			return fmt.Errorf("stopped: %w", context.Cause(ctx))
		}

		result := Result{Item: item, Kept: err, Records: records}
		if errors.Is(err, errAlready) {
			result.Kept, result.Already = nil, true
		}

		tell(result)
	}

	return nil
}

// Gone is what a run freed: what it removed itself, and not what somebody else did.
func (p *Plan) Gone(results []Result) (freed stock.Range, unsized int) {
	gone := make(map[stock.Key]bool)

	for _, result := range results {
		for _, id := range result.Records {
			gone[stock.Key{Kind: stock.KindRecord, ID: id}] = true

			if slices.Contains(result.Item.Unsized, id) {
				unsized++
			}
		}

		if result.Kept == nil && !result.Already && result.Item.Key.Kind != stock.KindRecord {
			maps.Copy(gone, result.Item.keys())
		}
	}

	return p.stock.Freed(gone), unsized
}

type runner struct {
	plan   *Plan
	daemon *engine.Daemon
}

func (r *runner) remove(ctx context.Context, item *Item) ([]string, error) {
	switch item.Key.Kind {
	case stock.KindImage:
		if item.OnlyName != "" {
			return nil, r.name(ctx, item)
		}

		return nil, r.image(ctx, item)
	case stock.KindContainer:
		return nil, r.container(ctx, item)
	case stock.KindVolume:
		return nil, r.volume(ctx, item)
	case stock.KindRecord:
	}

	return r.cache(ctx, item)
}

// already turns the answer that something does not exist into the news that somebody else removed it.
func already(err error) error {
	if engine.IsMissing(err) {
		return errAlready
	}

	return err
}

func (r *runner) container(ctx context.Context, item *Item) error {
	now, err := r.daemon.Container(ctx, item.Key.ID)
	if err != nil {
		return already(err)
	}

	if r.moved(item.Key.ID, &now) {
		return errStarted
	}

	refused := r.daemon.RemoveContainer(ctx, item.Key.ID)

	_, err = r.daemon.Container(ctx, item.Key.ID)

	switch {
	case engine.IsMissing(err) && refused != nil:
		// Two runs at once: the daemon refuses the second while the first one is at it.
		return errAlready
	case engine.IsMissing(err):
		return nil
	case refused != nil:
		return refused //nolint:wrapcheck // it says already what was tried
	default:
		return errors.Join(errRemains, err)
	}
}

// moved tells whether a container ran since the plan.
func (r *runner) moved(id string, now *engine.Container) bool {
	return slices.ContainsFunc(r.plan.stock.Containers, func(planned *stock.Container) bool {
		same := now.State.Status == planned.State && now.State.StartedAt.Equal(planned.Started) &&
			now.State.FinishedAt.Equal(planned.Finished)

		return planned.ID == id && !same
	})
}

func (r *runner) volume(ctx context.Context, item *Item) error {
	now, err := r.lookAtVolume(ctx, item)
	if err != nil {
		return err
	}

	planned := r.plan.stock.FindVolume(item.Key.ID)

	created, err := time.Parse(time.RFC3339, now.CreatedAt)
	if err == nil && !created.Equal(planned.Created) || now.UsageData != nil && now.UsageData.Size != planned.Size {
		return errChanged
	}

	err = r.daemon.RemoveVolume(ctx, item.Key.ID)
	if err != nil {
		return already(err)
	}

	_, err = r.lookAtVolume(ctx, item)

	switch {
	case errors.Is(err, errAlready):
		return nil
	case err != nil:
		return err
	default:
		return errRemains
	}
}

func (r *runner) lookAtVolume(ctx context.Context, item *Item) (*engine.Volume, error) {
	volumes, err := r.daemon.Volumes(ctx)
	if err != nil {
		return nil, fmt.Errorf("look at the volume again: %w", err)
	}

	for index := range volumes {
		if volumes[index].Name == item.Key.ID {
			return &volumes[index], nil
		}
	}

	return nil, errAlready
}

// cache removes the build cache of a plan, and returns the pieces that it removed itself.
func (r *runner) cache(ctx context.Context, item *Item) ([]string, error) {
	reach := engine.Unshared
	if r.plan.stock.Containerd {
		reach = engine.Everything
	}

	unused := r.plan.stock.Taken.Sub(r.plan.Cutoff) + time.Since(r.plan.stock.Began)

	pruned, err := r.daemon.PruneCache(ctx, unused, reach)
	if err != nil {
		return nil, err //nolint:wrapcheck // it says already what was tried
	}

	removed := slices.DeleteFunc(slices.Clone(item.Records), func(id string) bool {
		return !slices.Contains(pruned.CachesDeleted, id)
	})
	if len(removed) == len(item.Records) {
		return removed, nil
	}

	usage, err := r.daemon.Usage(ctx)
	if err != nil {
		return removed, fmt.Errorf("look whether it is gone: %w", err)
	}

	stays := 0

	for index := range usage.Cache {
		if slices.Contains(item.Records, usage.Cache[index].ID) {
			stays++
		}
	}

	switch {
	case stays > 0:
		return removed, fmt.Errorf("%d of its %s %w", stays, plain.Count(len(item.Records), "piece"), errUsed)
	case len(removed) == 0:
		return nil, errAlready
	default:
		return removed, nil
	}
}
