package plan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/umpty/layerdust/internal/engine"
	"github.com/umpty/layerdust/internal/plain"
	"github.com/umpty/layerdust/internal/stock"
)

// finish is how long a removal that has begun may still take after the user stopped the program.
const finish = 30 * time.Second

// noName is what older daemons list for an image without a name.
const noName = "<none>:<none>"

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

	deleted, err := r.daemon.RemoveImage(ctx, item.OnlyName)
	if deleted {
		return r.right(ctx, item, item.OnlyName)
	}

	return missingIsGone(err)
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
		if name != Leftover(image.ID) && name != noName {
			names = append(names, name)
		}
	}

	return names
}

// image removes an image by its names, one after another. The daemon has no way to say "only when nothing else has come
// to use it": removing by ID also takes a name that the image got a moment ago. But it removes an image only with its last
// name, so one with a new name stays, and it refuses to take the last name from an image that a container uses. An image
// without a name gets one of ours first.
func (r *runner) image(ctx context.Context, item *Item) error {
	now, err := r.daemon.Image(ctx, item.Key.ID, nil)
	if err != nil {
		return missingIsGone(err)
	}

	err = r.unchanged(ctx, item, &now)
	if err != nil {
		return err
	}

	ctx, cancel := patient(ctx)
	defer cancel()

	names := r.references(&now)
	if len(names) == 0 {
		err = r.daemon.Tag(ctx, item.Key.ID, stock.LeftoverRepository, leftoverTag(item.Key.ID))
		if err != nil {
			return missingIsGone(err)
		}

		names = []string{Leftover(item.Key.ID)}
	}

	taken, err := r.takeNames(ctx, item, names)
	if err != nil {
		return errors.Join(err, r.giveBack(ctx, item, taken))
	}

	return r.gone(ctx, item)
}

// patient lets a removal that has begun come to its end. When the user stops the program it gets a little more time.
func patient(ctx context.Context) (context.Context, context.CancelFunc) {
	steps, cancel := context.WithCancel(context.WithoutCancel(ctx))
	release := context.AfterFunc(ctx, func() { time.AfterFunc(finish, cancel) })

	return steps, func() {
		release()
		cancel()
	}
}

// unchanged compares an image with the plan.
func (r *runner) unchanged(ctx context.Context, item *Item, now *engine.Image) error {
	for _, name := range tags(now) {
		if !slices.Contains(item.Names, name) && !slices.Contains(item.Digests, name) {
			return errRenamed
		}
	}

	return r.unused(ctx, item.Key.ID)
}

// references are the names that hold an image. The store of containerd shows a name with a hash for every image, and only
// those among the tags are real.
func (r *runner) references(now *engine.Image) []string {
	names := slices.DeleteFunc(slices.Clone(now.RepoTags), func(name string) bool { return name == noName })
	if !r.plan.stock.Containerd {
		names = append(names, now.RepoDigests...)
	}

	return names
}

func (r *runner) takeNames(ctx context.Context, item *Item, names []string) ([]string, error) {
	var taken []string

	for _, name := range names {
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

		deleted, err := r.daemon.RemoveImage(ctx, name)
		if err != nil && !engine.IsMissing(err) {
			return taken, err //nolint:wrapcheck // it says already what was tried
		}

		if deleted {
			return taken, r.right(ctx, item, name)
		}

		taken = append(taken, name)
	}

	return taken, nil
}

// right makes sure that the image that went with a name is the planned one. When it is not, the name had moved to that
// other image in the moment before. The daemon offers no way to prevent this, so it is told.
func (r *runner) right(ctx context.Context, item *Item, name string) error {
	_, err := r.daemon.Image(ctx, item.Key.ID, nil)
	if err == nil {
		return fmt.Errorf("%s: %w", plain.Text(name), errNewer)
	}

	return missingIsGone(err)
}

func (r *runner) gone(ctx context.Context, item *Item) error {
	after, err := r.daemon.Image(ctx, item.Key.ID, nil)
	if err != nil {
		return missingIsGone(err)
	}

	for _, name := range tags(&after) {
		if !slices.Contains(item.Names, name) && !slices.Contains(item.Digests, name) {
			return errRenamed
		}
	}

	return errRemains
}

// giveBack restores the names of an image that stays after all. A name of ours cannot go when it is the last. The next run
// knows it, and sees the image as one without a name.
func (r *runner) giveBack(ctx context.Context, item *Item, taken []string) error {
	for _, name := range taken {
		if strings.Contains(name, "@") || name == Leftover(item.Key.ID) {
			continue
		}

		repository, tag := splitName(name)
		if err := r.daemon.Tag(ctx, item.Key.ID, repository, tag); err != nil {
			return fmt.Errorf("give the name %s back: %w", plain.Text(name), err)
		}
	}

	return nil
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
