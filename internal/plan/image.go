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
	errKeepsNewer = errors.New("these names belong to a newer image now, and stay there")
	errGiveBack   = errors.New("it lost names that could not be given back, which this does")
	errOurs       = errors.New("it keeps the name")
	errMaybeOurs  = errors.New("it may keep this name, which the next run takes away")
	errOther      = errors.New("another run was at it in the same moment, and it is still there")
	errAlone      = errors.New("no other image has a name")
)

// name takes one name from an image that stays under another.
func (r *runner) name(ctx context.Context, item *Item) error {
	now, err := r.daemon.Image(ctx, item.OnlyName, nil)
	if err != nil {
		return already(err)
	}

	if now.ID != item.Key.ID {
		return errMoved
	}

	if len(tags(now.RepoTags)) < 2 { //nolint:mnd // the name that goes and one that stays
		return errRenamed
	}

	removed, err := r.daemon.RemoveImage(ctx, r.exact(item, item.OnlyName))

	switch {
	case engine.IsMissing(err):
		return r.vanished(ctx, item, item.OnlyName)
	case err != nil:
		return err //nolint:wrapcheck // it says already what was tried
	case removed.Image:
		return r.wrong(ctx, item, item.OnlyName)
	default:
		return nil
	}
}

// vanished tells an image that somebody else removed from one whose name moved to a new image. The store of containerd
// drops the old image then.
func (r *runner) vanished(ctx context.Context, item *Item, names ...string) error {
	if r.elsewhere(ctx, item, names) {
		return errMoved
	}

	return errAlready
}

func (r *runner) elsewhere(ctx context.Context, item *Item, names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		now, err := r.daemon.Image(ctx, name, nil)

		return err == nil && now.ID != item.Key.ID
	})
}

// tags are the names of an image, without those that this program gives.
func tags(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		return strings.HasPrefix(name, stock.LeftoverRepository) || name == noName
	})
}

// exact is a name that means the planned image only. The store of containerd takes the hash behind a name for a
// condition: when the name has moved to another image, there is nothing with both, and nothing goes.
func (r *runner) exact(item *Item, name string) string {
	if !r.plan.stock.Containerd || strings.Contains(name, "@") {
		return name
	}

	return name + "@" + item.Key.ID
}

// image removes an image with all its names, unless something came to use it after the plan. The daemon has no way to say
// that, so each step is one that it refuses, or that does nothing, when the image is not what it was.
func (r *runner) image(ctx context.Context, item *Item) error {
	now, err := r.daemon.Image(ctx, item.Key.ID, nil)
	if engine.IsMissing(err) {
		return r.vanished(ctx, item, item.Names...)
	}

	if err != nil {
		return err //nolint:wrapcheck // it says already what was tried
	}

	err = r.unchanged(ctx, item, &now)
	if err != nil {
		return err
	}

	ctx, cancel := patient(ctx)
	defer cancel()

	taken, err := r.takeImage(ctx, item, &now)

	switch {
	case errors.Is(err, errWent):
		// The later names moved to another image meanwhile, so the last one went before its turn.
		return nil
	case errors.Is(err, errAlready):
		return r.vanished(ctx, item, item.Names...)
	case err == nil:
		return nil
	}

	err = errors.Join(err, r.giveBack(ctx, item, taken))
	if ours := Leftover(item.Key.ID); r.needsName(item, &now) || slices.Contains(now.RepoTags, ours) {
		err = errors.Join(err, dropLeftover(ctx, r.daemon, item.Key.ID, ours))
	}

	return err
}

// needsName tells whether an image has nothing by which it could be removed safely, so that it gets a name of ours.
func (r *runner) needsName(item *Item, now *engine.Image) bool {
	named := slices.ContainsFunc(now.RepoTags, func(name string) bool { return name != noName && name != Leftover(item.Key.ID) })

	return !named && (r.plan.stock.Containerd || len(now.RepoDigests) == 0)
}

// takeImage removes an image in the way that its store allows. It returns the names that went before something failed.
func (r *runner) takeImage(ctx context.Context, item *Item, now *engine.Image) ([]string, error) {
	names := slices.DeleteFunc(slices.Clone(now.RepoTags), func(name string) bool { return name == noName })

	switch {
	case r.needsName(item, now):
		return nil, r.nameless(ctx, item)
	case r.plan.stock.Containerd:
		return r.byName(ctx, item, names)
	default:
		return r.byID(ctx, item, names, now.RepoDigests)
	}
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

// unchanged compares an image with the plan, and asks the registry again when the plan relies on it.
func (r *runner) unchanged(ctx context.Context, item *Item, now *engine.Image) error {
	if r.renamed(item, now) {
		return errRenamed
	}

	containers, err := r.daemon.Containers(ctx)
	if err != nil {
		return fmt.Errorf("look who uses it: %w", err)
	}

	names := slices.Concat(item.Names, item.Digests)

	for index := range containers {
		mounted := slices.ContainsFunc(containers[index].Mounts, func(mount engine.Mount) bool {
			return mount.Type == "image" && stock.Means(mount.Name, item.Key.ID, names)
		})
		if containers[index].ImageID == item.Key.ID || mounted {
			return errTaken
		}
	}

	if !item.Pullable {
		return nil
	}

	answer, err := AskRegistry(ctx, r.daemon, &stock.Image{ID: item.Key.ID, Names: item.Names, Digests: item.Digests})
	if err != nil {
		return err
	}

	return answer.refusal()
}

func (*runner) renamed(item *Item, now *engine.Image) bool {
	return slices.ContainsFunc(tags(now.RepoTags), func(name string) bool {
		return !slices.Contains(item.Names, name) && !slices.Contains(item.Digests, name)
	})
}

// nameless removes an image without a name. It gets a name of ours first and then loses it, because an image goes only
// with its last name: when somebody names it meanwhile, it stays.
func (r *runner) nameless(ctx context.Context, item *Item) error {
	var removed engine.Removed

	err := r.daemon.Tag(ctx, item.Key.ID, stock.LeftoverRepository, leftoverTag(item.Key.ID))
	if err == nil {
		removed, err = r.daemon.RemoveImage(ctx, r.exact(item, Leftover(item.Key.ID)))
	}

	switch {
	case engine.IsMissing(err):
		// Only our name is missing for sure. A second run uses the same one, and can have taken it back.
		if err = r.still(ctx, item); errors.Is(err, errRemains) {
			return errOther
		}

		return err
	case err != nil:
		return err
	case removed.Image:
		return nil
	default:
		return r.still(ctx, item)
	}
}

// byName removes an image from the store of containerd. It returns the names that went before something failed.
func (r *runner) byName(ctx context.Context, item *Item, names []string) ([]string, error) {
	var taken []string

	for _, name := range names {
		removed, err := r.daemon.RemoveImage(ctx, r.exact(item, name))
		if engine.IsMissing(err) {
			continue
		}

		if err != nil {
			return append(taken, unsure(name, err)...), err
		}

		if removed.Image {
			return nil, nil
		}

		taken = append(taken, name)
	}

	return taken, r.still(ctx, item)
}

// byID removes an image from the older stores. They know no condition, so the last name goes by the ID of the image: that
// takes no other image, and is refused when the image has a second name. The names before it can only go as they are.
func (r *runner) byID(ctx context.Context, item *Item, names, digests []string) ([]string, error) {
	all := slices.Concat(names, digests)
	last := all[max(len(names)-1, 0)]

	taken, err := r.takeNames(ctx, item, names[:max(len(names)-1, 0)])
	if err != nil {
		return taken, err
	}

	for _, digest := range digests {
		// Those of the repository of the last name go with it.
		if repository(digest) == repository(last) {
			continue
		}

		_, err = r.daemon.RemoveImage(ctx, digest)
		if err != nil && !engine.IsMissing(err) {
			return append(taken, unsure(digest, err)...), err
		}

		taken = append(taken, digest)
	}

	removed, err := r.daemon.RemoveImage(ctx, item.Key.ID)

	switch {
	case engine.IsMissing(err):
		return nil, errAlready
	case err != nil:
		return append(taken, unsure(last, err)...), r.why(ctx, item, err)
	case !removed.Image:
		return append(taken, last), r.still(ctx, item)
	default:
		return nil, lost(item, removed.Names)
	}
}

// why explains a refusal to remove by ID. The daemon does not tell a name that came meanwhile from a plain fault.
func (r *runner) why(ctx context.Context, item *Item, refused error) error {
	now, err := r.daemon.Image(ctx, item.Key.ID, nil)
	if err == nil && r.renamed(item, &now) {
		return errRenamed
	}

	return refused
}

// lost looks for a name among those that went with an image which nobody planned.
func lost(item *Item, names []string) error {
	for _, name := range names {
		if !strings.Contains(name, "@") && !slices.Contains(item.Names, name) && name != Leftover(item.Key.ID) {
			return fmt.Errorf("%w: %s", errLost, plain.Text(name))
		}
	}

	return nil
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

		removed, err := r.daemon.RemoveImage(ctx, name)
		if err != nil && !engine.IsMissing(err) {
			return append(taken, unsure(name, err)...), err
		}

		if removed.Image {
			return taken, r.wrong(ctx, item, name)
		}

		taken = append(taken, name)
	}

	return taken, nil
}

// unsure returns the name when the daemon did not answer, because then nobody knows whether it went.
func unsure(name string, err error) []string {
	if _, refused := errors.AsType[*engine.RefusalError](err); refused {
		return nil
	}

	return []string{name}
}

// wrong says what happened when an image went with a name that was not its last: either the name had moved to a newer image
// in the moment before, or the other names were gone.
func (r *runner) wrong(ctx context.Context, item *Item, name string) error {
	_, err := r.daemon.Image(ctx, item.Key.ID, nil)

	switch {
	case engine.IsMissing(err):
		return fmt.Errorf("%s: %w", plain.Text(name), errWent)
	case err != nil:
		return fmt.Errorf("look at the image: %w", err)
	default:
		return fmt.Errorf("%s: %w", plain.Text(name), errNewer)
	}
}

// still says why an image is there after its planned names are gone.
func (r *runner) still(ctx context.Context, item *Item) error {
	now, err := r.daemon.Image(ctx, item.Key.ID, nil)
	if err != nil {
		return already(err)
	}

	if r.renamed(item, &now) {
		return errRenamed
	}

	if r.elsewhere(ctx, item, item.Names) {
		return errMoved
	}

	return errRemains
}

// giveBack restores the names of an image that stays after all. A name that somebody gave to a newer image meanwhile
// stays with that one. What cannot be restored is told, with the command that does it.
func (r *runner) giveBack(ctx context.Context, item *Item, taken []string) error {
	var moved, commands []string

	for _, name := range taken {
		if name == Leftover(item.Key.ID) {
			continue
		}

		now, err := r.daemon.Image(ctx, name, nil)
		if err == nil && now.ID != item.Key.ID {
			moved = append(moved, plain.Text(name))
		}

		if err == nil || engine.IsMissing(err) && r.tag(ctx, item, name) == nil {
			continue
		}

		commands = append(commands, r.command(item, name))
	}

	var faults []error

	if len(moved) > 0 {
		faults = append(faults, fmt.Errorf("%w: %s", errKeepsNewer, strings.Join(moved, ", ")))
	}

	if len(commands) > 0 {
		faults = append(faults, fmt.Errorf("%w: %s", errGiveBack, strings.Join(commands, " && ")))
	}

	return errors.Join(faults...)
}

// command is what gives an image a name back by hand. One with a hash comes only from its registry.
func (r *runner) command(item *Item, name string) string {
	if strings.Contains(name, "@") {
		return r.plan.docker() + " pull " + plain.Quote(name)
	}

	return r.plan.docker() + " tag " + plain.ShortID(item.Key.ID) + " " + plain.Quote(name)
}

func (r *runner) tag(ctx context.Context, item *Item, name string) error {
	if strings.Contains(name, "@") {
		return errGiveBack
	}

	repository, tag := splitName(name)

	if err := r.daemon.Tag(ctx, item.Key.ID, repository, tag); err != nil {
		return fmt.Errorf("give a name back: %w", err)
	}

	return nil
}

func splitName(name string) (repository, tag string) {
	if colon := strings.LastIndexByte(name, ':'); colon > strings.LastIndexByte(name, '/') {
		return name[:colon], name[colon+1:]
	}

	return name, "latest"
}

// Tidy takes the names away that a run left behind which was killed, except from the images that go anyway.
func (p *Plan) Tidy(ctx context.Context, daemon *engine.Daemon, images []*stock.Image) error {
	var faults []error

	for _, image := range images {
		planned := slices.ContainsFunc(p.Items, func(item *Item) bool {
			return item.Key == stock.Key{Kind: stock.KindImage, ID: image.ID}
		})
		if image.Leftover != "" && !planned {
			faults = append(faults, dropLeftover(ctx, daemon, image.ID, image.Leftover))
		}
	}

	return errors.Join(faults...)
}

// dropLeftover takes our name from an image that stays. The last name would take the image along, so without another name
// ours first moves to an image that has one of its own.
func dropLeftover(ctx context.Context, daemon *engine.Daemon, id, name string) error {
	now, err := daemon.Image(ctx, name, nil)
	if engine.IsMissing(err) || err == nil && now.ID != id {
		return nil
	}

	if err == nil && len(tags(now.RepoTags)) == 0 {
		err = moveLeftover(ctx, daemon, id, name)
	}

	if err == nil {
		_, err = daemon.RemoveImage(ctx, name)
	}

	_, refused := errors.AsType[*engine.RefusalError](err)

	switch {
	case err == nil, engine.IsMissing(err):
		return nil
	case refused, errors.Is(err, errAlone):
		return fmt.Errorf("%w %s: %w", errOurs, name, err)
	default:
		return fmt.Errorf("%w: %s: %w", errMaybeOurs, name, err)
	}
}

func moveLeftover(ctx context.Context, daemon *engine.Daemon, id, name string) error {
	images, err := daemon.Images(ctx)
	if err != nil {
		return fmt.Errorf("look for another image: %w", err)
	}

	repository, tag := splitName(name)

	for index := range images {
		if images[index].ID != id && len(tags(images[index].RepoTags)) > 0 {
			return daemon.Tag(ctx, images[index].ID, repository, tag) //nolint:wrapcheck // the caller says which name
		}
	}

	return errAlone
}
