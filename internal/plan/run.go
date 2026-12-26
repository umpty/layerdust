package plan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/umpty/layerdust/internal/engine"
	"github.com/umpty/layerdust/internal/plain"
	"github.com/umpty/layerdust/internal/stock"
)

// finish is how long the last steps of a removal may take after the user stopped the program.
const finish = 30 * time.Second

var (
	errMoved     = errors.New("the name went to another image after the plan")
	errNewer     = errors.New("the name moved to a newer image at this very moment, and that image is gone: make it again")
	errRenamed   = errors.New("it got or lost a name after the plan")
	errTaken     = errors.New("a container came to use it after the plan")
	errStarted   = errors.New("it was started after the plan")
	errChanged   = errors.New("it changed after the plan")
	errRemains   = errors.New("the daemon said yes, but it is still there")
	errUsedAgain = errors.New("came into use after the plan")
)

// Result is what became of one item.
type Result struct {
	// Item is what was to go.
	Item *Item
	// Kept is why it is still there, or nothing.
	Kept error
}

// Run removes what is planned, one item after another, and tells the result of each. Everything is looked at again right
// before it goes. It stops early only when the user stops the program.
func (p *Plan) Run(ctx context.Context, daemon *engine.Daemon, tell func(Result)) error {
	runner := &runner{plan: p, daemon: daemon}

	for _, item := range p.Items {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("stopped: %w", context.Cause(ctx))
		}

		err := runner.remove(ctx, item)
		if err != nil && ctx.Err() != nil {
			return fmt.Errorf("stopped: %w", context.Cause(ctx))
		}

		tell(Result{Item: item, Kept: err})
	}

	return nil
}

type runner struct {
	plan   *Plan
	daemon *engine.Daemon
}

func (r *runner) remove(ctx context.Context, item *Item) error {
	switch item.Key.Kind {
	case stock.KindImage:
		if item.OnlyName != "" {
			return r.name(ctx, item)
		}

		return r.image(ctx, item)
	case stock.KindContainer:
		return r.container(ctx, item)
	case stock.KindVolume:
		return r.volume(ctx, item)
	case stock.KindRecord:
	}

	return r.cache(ctx, item)
}

func (r *runner) name(ctx context.Context, item *Item) error {
	now, err := r.daemon.Image(ctx, item.OnlyName, nil)
	if err != nil {
		return missingIsGone(err)
	}

	if now.ID != item.Key.ID {
		return errMoved
	}

	if len(tags(&now)) < 2 { //nolint:mnd // the name that goes and one that stays
		return errRenamed
	}

	return r.takeName(ctx, item.OnlyName)
}

// missingIsGone takes an object that someone else removed meanwhile for removed.
func missingIsGone(err error) error {
	if engine.IsMissing(err) {
		return nil
	}

	return err
}

func tags(image *engine.Image) []string {
	names := make([]string, 0, len(image.RepoTags))

	for _, name := range image.RepoTags {
		if name != Leftover(image.ID) && name != "<none>:<none>" {
			names = append(names, name)
		}
	}

	return names
}

// image removes an image. The daemon has no way to say "only when nothing else has come to use it": removing by ID also
// takes a name that the image got a moment ago. So the image first gets a name of ours, then loses the planned names, and
// then ours. The daemon removes the image with its last name only, so it stays when it has a new one.
func (r *runner) image(ctx context.Context, item *Item) error {
	if gone, err := r.unchanged(ctx, item); gone || err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finish)
	defer cancel()

	err := r.daemon.Tag(ctx, item.Key.ID, stock.LeftoverRepository, leftoverTag(item.Key.ID))
	if err != nil {
		return missingIsGone(err)
	}

	taken, err := r.takeNames(ctx, item)
	if err == nil {
		_, err = r.daemon.RemoveImage(ctx, Leftover(item.Key.ID))
		err = missingIsGone(err)
	}

	if err != nil {
		return errors.Join(err, r.giveBack(ctx, item, taken))
	}

	after, err := r.daemon.Image(ctx, item.Key.ID, nil)

	switch {
	case engine.IsMissing(err):
		return nil
	case err != nil:
		return fmt.Errorf("look whether it is gone: %w", err)
	case len(tags(&after)) > 0:
		return errRenamed
	default:
		return errRemains
	}
}

// unchanged compares an image with the plan. It also tells when the image is gone already.
func (r *runner) unchanged(ctx context.Context, item *Item) (gone bool, err error) {
	now, err := r.daemon.Image(ctx, item.Key.ID, nil)
	if err != nil {
		return engine.IsMissing(err), missingIsGone(err)
	}

	for _, name := range tags(&now) {
		if !slices.Contains(item.Names, name) && !slices.Contains(item.Digests, name) {
			return false, errRenamed
		}
	}

	return false, r.unused(ctx, item.Key.ID)
}

func (r *runner) takeNames(ctx context.Context, item *Item) ([]string, error) {
	var taken []string

	for _, name := range slices.Concat(item.Names, item.Digests) {
		now, err := r.daemon.Image(ctx, name, nil)
		if engine.IsMissing(err) {
			continue
		}

		if err != nil {
			return taken, fmt.Errorf("look at a name: %w", err)
		}

		if now.ID != item.Key.ID {
			return taken, errMoved
		}

		if err := r.takeName(ctx, name); err != nil {
			return taken, err
		}

		if slices.Contains(item.Names, name) {
			taken = append(taken, name)
		}
	}

	return taken, nil
}

// takeName removes a name of an image that has others. When an image goes with it, the name had moved to that image in
// the moment before. The daemon offers no way to prevent this, so it is told.
func (r *runner) takeName(ctx context.Context, name string) error {
	deleted, err := r.daemon.RemoveImage(ctx, name)
	if deleted {
		return fmt.Errorf("%s: %w", plain.Text(name), errNewer)
	}

	return missingIsGone(err)
}

// giveBack restores the names of an image that stays after all.
func (r *runner) giveBack(ctx context.Context, item *Item, taken []string) error {
	for _, name := range taken {
		repository, tag := splitName(name)
		if err := r.daemon.Tag(ctx, item.Key.ID, repository, tag); err != nil {
			return fmt.Errorf("give the name %s back: %w", plain.Text(name), err)
		}
	}

	now, err := r.daemon.Image(ctx, item.Key.ID, nil)
	if err != nil {
		return missingIsGone(err)
	}

	if len(tags(&now)) == 0 {
		// Without another name ours cannot go either. The next run knows it and sees the image as one without a name.
		return nil
	}

	return r.takeName(ctx, Leftover(item.Key.ID))
}

func splitName(name string) (repository, tag string) {
	for index := len(name) - 1; index >= 0 && name[index] != '/'; index-- {
		if name[index] == ':' {
			return name[:index], name[index+1:]
		}
	}

	return name, "latest"
}

func (r *runner) unused(ctx context.Context, id string) error {
	containers, err := r.daemon.Containers(ctx)
	if err != nil {
		return fmt.Errorf("look who uses it: %w", err)
	}

	for index := range containers {
		if containers[index].ImageID == id {
			return errTaken
		}
	}

	return nil
}

func (r *runner) container(ctx context.Context, item *Item) error {
	now, err := r.daemon.Container(ctx, item.Key.ID)
	if err != nil {
		return missingIsGone(err)
	}

	for _, planned := range r.plan.stock.Containers {
		if planned.ID == item.Key.ID && (now.State.Status != planned.State || !now.State.StartedAt.Equal(planned.Started) ||
			!now.State.FinishedAt.Equal(planned.Finished)) {
			return errStarted
		}
	}

	if err := missingIsGone(r.daemon.RemoveContainer(ctx, item.Key.ID)); err != nil {
		return err
	}

	if _, err := r.daemon.Container(ctx, item.Key.ID); !engine.IsMissing(err) {
		return errors.Join(errRemains, err)
	}

	return nil
}

func (r *runner) volume(ctx context.Context, item *Item) error {
	volumes, err := r.daemon.Volumes(ctx)
	if err != nil {
		return fmt.Errorf("look at the volume again: %w", err)
	}

	place := func(volumes []engine.Volume) int {
		return slices.IndexFunc(volumes, func(volume engine.Volume) bool { return volume.Name == item.Key.ID })
	}

	index := place(volumes)
	if index < 0 {
		return nil
	}

	now, planned := &volumes[index], r.plan.stock.FindVolume(item.Key.ID)

	created, err := time.Parse(time.RFC3339, now.CreatedAt)
	if err == nil && !created.Equal(planned.Created) || now.UsageData != nil && now.UsageData.Size != planned.Size {
		return errChanged
	}

	err = missingIsGone(r.daemon.RemoveVolume(ctx, item.Key.ID))
	if err != nil {
		return err
	}

	volumes, err = r.daemon.Volumes(ctx)
	if err != nil {
		return fmt.Errorf("look whether it is gone: %w", err)
	}

	if place(volumes) >= 0 {
		return errRemains
	}

	return nil
}

func (r *runner) cache(ctx context.Context, item *Item) error {
	reach := engine.Unshared
	if r.plan.stock.Containerd {
		reach = engine.Everything
	}

	unused := r.plan.stock.Taken.Sub(r.plan.Cutoff) + time.Since(r.plan.stock.Began)

	pruned, err := r.daemon.PruneCache(ctx, unused, reach)
	if err != nil {
		return err //nolint:wrapcheck // it says already what was tried
	}

	stays := 0

	for _, id := range item.Records {
		if !slices.Contains(pruned.CachesDeleted, id) {
			stays++
		}
	}

	if stays == 0 {
		return nil
	}

	usage, err := r.daemon.Usage(ctx)
	if err != nil {
		return fmt.Errorf("look whether it is gone: %w", err)
	}

	stays = 0

	for index := range usage.Cache {
		if slices.Contains(item.Records, usage.Cache[index].ID) {
			stays++
		}
	}

	if stays > 0 {
		return fmt.Errorf("%d of its %s %w", stays, plain.Count(len(item.Records), "piece"), errUsedAgain)
	}

	return nil
}
