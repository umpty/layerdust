package stock

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umpty/layerdust/internal/engine"
	"github.com/umpty/layerdust/internal/plain"
)

const (
	atOnce   = 8
	megabyte = 1 << 20
	// firstRelease is when docker came out. An image from before then has a made up date.
	firstRelease = 1363737600
	noName       = "<none>"
	kindImage    = "image"
	kindVolume   = "volume"
	composed     = "com.docker.compose.project"
	stacked      = "com.docker.stack.namespace"
	anonymous    = "com.docker.volume.anonymous"

	// LeftoverRepository holds the names that an image gets for the moment of its removal. No registry can have it.
	LeftoverRepository = "layerdust.invalid/leftover"
)

// Options say how to take stock.
type Options struct {
	// LogLimit is how much of a log is read at most.
	LogLimit int64
	// Since is how far back it matters when an image arrived.
	Since time.Duration
	// Progress is told what is read, how far it is and how much there is.
	Progress func(what string, done, total int)
}

type gatherer struct {
	daemon  *engine.Daemon
	options Options
	stock   *Stock
	layers  map[string]*layer
	shared  map[string]int64
	seen    map[string]time.Time
	served  []engine.Service
	foreign map[string]int
	lock    sync.Mutex
}

// Take reads everything the daemon has. An object that disappears meanwhile is left out.
func Take(ctx context.Context, daemon *engine.Daemon, options Options) (*Stock, error) {
	gather := &gatherer{
		daemon:  daemon,
		options: options,
		stock:   &Stock{Taken: daemon.Info.SystemTime, Began: time.Now(), Containerd: daemon.Info.Containerd()},
		layers:  make(map[string]*layer),
		shared:  make(map[string]int64),
		seen:    make(map[string]time.Time),
		foreign: make(map[string]int),
	}

	options.Progress("disk usage", 0, 0)

	usage, err := daemon.Usage(ctx)
	if err != nil {
		return nil, fmt.Errorf("take stock: %w", err)
	}

	images, err := daemon.Images(ctx)
	if err != nil {
		return nil, fmt.Errorf("take stock: %w", err)
	}

	if err := gather.containers(ctx, usage.Containers); err != nil {
		return nil, fmt.Errorf("take stock: %w", err)
	}

	if err := gather.surroundings(ctx, options.Since); err != nil {
		return nil, fmt.Errorf("take stock: %w", err)
	}

	gather.volumes(usage.Volumes)

	if err := gather.images(ctx, usage.Images, images); err != nil {
		return nil, fmt.Errorf("take stock: %w", err)
	}

	gather.store(newRecords(usage.Cache, gather.stock.Containerd))
	gather.goneImages(usage.Containers)

	if err := gather.others(ctx); err != nil {
		return nil, fmt.Errorf("take stock: %w", err)
	}

	return gather.stock, nil
}

// each runs work on every item, a few at once, and stops at the first fault.
func each[T any](ctx context.Context, items []T, work func(context.Context, *T) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	var group sync.WaitGroup

	next := make(chan *T)

	for range min(atOnce, len(items)) {
		group.Go(func() {
			for item := range next {
				if err := work(ctx, item); err != nil {
					cancel(err)
				}
			}
		})
	}

	for index := range items {
		select {
		case next <- &items[index]:
		case <-ctx.Done():
		}
	}

	close(next)
	group.Wait()

	if ctx.Err() != nil {
		return fmt.Errorf("stopped: %w", context.Cause(ctx))
	}

	return nil
}

func (g *gatherer) containers(ctx context.Context, summaries []engine.ContainerSummary) error {
	containers := make([]*Container, len(summaries))
	for index := range summaries {
		containers[index] = newContainer(&summaries[index])
	}

	done := 0

	err := each(ctx, containers, func(ctx context.Context, item **Container) error {
		container := *item

		details, err := g.daemon.Container(ctx, container.ID)
		if engine.IsMissing(err) {
			container.ID = ""

			return nil
		}

		if err != nil {
			return fmt.Errorf("look at a container: %w", err)
		}

		container.State = details.State.Status
		container.Apparent = !g.stock.Containerd && container.Size > 0
		container.Started, container.Finished = details.State.StartedAt, details.State.FinishedAt
		container.Log = readLog(ctx, g.daemon, container.ID, &details, g.options.LogLimit)

		g.lock.Lock()
		defer g.lock.Unlock()

		done++
		g.options.Progress("containers", done, len(containers))

		return nil
	})
	if err != nil {
		return err
	}

	g.stock.Containers = slices.DeleteFunc(containers, func(container *Container) bool { return container.ID == "" })

	for _, container := range g.stock.Containers {
		key := []Key{{KindContainer, container.ID}}
		g.stock.Assets = append(g.stock.Assets,
			&Asset{Part: PartContainers, Size: container.Size, Holders: key, Apparent: container.Apparent},
			&Asset{Part: PartLogs, Size: container.Log.Size, Holders: key})
		g.unmeasuredLog(container)
	}

	return nil
}

func (g *gatherer) unmeasuredLog(container *Container) {
	name := plain.Text(container.Name)

	if container.Log.Partial {
		g.skipf("the rest of the log of the container %s, which is longer than %s", name, plain.Size(container.Log.Size))
	}

	if container.Log.Unread != "" {
		g.skipf("the log of the container %s, %s", name, plain.Text(container.Log.Unread))
	}
}

// surroundings reads what the daemon remembers of the arrival of images, and which services a swarm has.
func (g *gatherer) surroundings(ctx context.Context, since time.Duration) error {
	events, err := g.daemon.Events(ctx, g.stock.Taken.Add(-since))
	if err != nil {
		return fmt.Errorf("look at the images: %w", err)
	}

	for index := range events {
		event := &events[index]
		if slices.Contains([]string{"create", "load", "import", "pull", "tag"}, event.Action) {
			g.seen[event.Actor.ID] = time.Unix(0, event.TimeNano)
		}
	}

	g.served, err = g.daemon.Services(ctx)
	if err != nil {
		return fmt.Errorf("look at the swarm: %w", err)
	}

	if swarm := g.daemon.Info.Swarm; swarm.LocalNodeState == "active" && !swarm.ControlAvailable {
		g.skipf("what the services of the swarm ask for, which only its managers know")
	}

	return nil
}

func (g *gatherer) skipf(format string, values ...any) {
	g.stock.Unmeasured = append(g.stock.Unmeasured, fmt.Sprintf(format, values...))
}

func newContainer(summary *engine.ContainerSummary) *Container {
	container := &Container{
		ID:        summary.ID,
		Name:      plain.ShortID(summary.ID),
		Image:     summary.ImageID,
		ImageName: summary.Image,
		Project:   project(summary.Labels),
		State:     summary.State,
		Created:   time.Unix(summary.Created, 0),
		Size:      max(summary.SizeRw, 0),
	}

	for _, name := range summary.Names {
		// A name with a second slash is that of a link from another container.
		if name = strings.TrimPrefix(name, "/"); name != "" && !strings.Contains(name, "/") {
			container.Name = name
		}
	}

	for _, mount := range summary.Mounts {
		if mount.Type == kindVolume && mount.Name != "" {
			container.Volumes = append(container.Volumes, mount.Name)
		}

		if mount.Type == kindImage && mount.Name != "" {
			container.Images = append(container.Images, mount.Name)
		}
	}

	return container
}

func project(labels map[string]string) string {
	return cmp.Or(labels[composed], labels[stacked])
}

func (g *gatherer) volumes(given []engine.Volume) {
	for index := range given {
		volume := newVolume(&given[index])

		for _, container := range g.stock.Containers {
			if slices.Contains(container.Volumes, volume.Name) {
				volume.Containers = append(volume.Containers, container.ID)
				volume.Project = cmp.Or(volume.Project, container.Project)
			}
		}

		for index := range g.served {
			spec := &g.served[index].Spec
			if slices.Contains(spec.TaskTemplate.ContainerSpec.Mounts, engine.ServiceMount{Type: kindVolume, Source: volume.Name}) {
				volume.Services = append(volume.Services, spec.Name)
			}
		}

		switch {
		case volume.Elsewhere:
			g.skipf("the volume %s, whose data is outside the store of Docker", plain.Text(volume.Name))
		case volume.Size < 0:
			g.skipf("the volume %s, for which Docker gives no size", plain.Text(volume.Name))
		default:
			g.stock.Assets = append(g.stock.Assets,
				&Asset{Part: PartVolumes, Size: volume.Size, Holders: []Key{{KindVolume, volume.Name}}, Apparent: true})
		}

		g.stock.Volumes = append(g.stock.Volumes, volume)
	}
}

func newVolume(given *engine.Volume) *Volume {
	_, marked := given.Labels[anonymous]
	volume := &Volume{
		Name: given.Name, Driver: given.Driver, Size: -1, Project: project(given.Labels),
		Elsewhere: given.Driver != "local" || given.Options["type"] != "" || given.Options["device"] != "",
		Anonymous: marked || isHash(given.Name),
	}

	if created, err := time.Parse(time.RFC3339, given.CreatedAt); err == nil {
		volume.Created = created
	}

	if given.UsageData != nil {
		volume.Size, volume.Claimed = given.UsageData.Size, given.UsageData.RefCount
	}

	return volume
}

func isHash(name string) bool {
	return len(name) == nameLimit && strings.Trim(name, "0123456789abcdef") == ""
}

func (g *gatherer) images(ctx context.Context, counted, listed []engine.ImageSummary) error {
	claimed := make(map[string]int64, len(counted))
	for index := range counted {
		claimed[counted[index].ID] = counted[index].Containers
	}

	for index := range listed {
		listed[index].Containers = max(listed[index].Containers, claimed[listed[index].ID])
	}

	images := make([]*Image, len(listed))
	places := make([]int, len(listed))

	for index := range places {
		places[index] = index
	}

	done := 0

	err := each(ctx, places, func(ctx context.Context, place *int) error {
		image, variants, err := g.image(ctx, &listed[*place])
		if engine.IsMissing(err) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("look at an image: %w", err)
		}

		images[*place] = image

		g.lock.Lock()
		defer g.lock.Unlock()

		g.shared[image.ID] = listed[*place].SharedSize

		for _, layers := range variants {
			g.stack(image.ID, layers)
		}

		done++
		g.options.Progress("images", done, len(images))

		return nil
	})
	if err != nil {
		return err
	}

	g.stock.Images = slices.DeleteFunc(images, func(image *Image) bool { return image == nil })

	return nil
}

type described struct {
	names []string
	steps []engine.Step
}

func (g *gatherer) image(ctx context.Context, summary *engine.ImageSummary) (*Image, []described, error) {
	image := newImage(summary)

	details, variants, err := g.variants(ctx, summary)
	if err != nil {
		return image, nil, err
	}

	image.Tagged = details.Metadata.LastTagTime
	image.Origin = g.origin(image, &details)
	image.Arrived = g.arrived(image, &details, variants)

	for index := range g.served {
		if spec := &g.served[index].Spec; image.is(spec.TaskTemplate.ContainerSpec.Image) {
			image.Services = append(image.Services, spec.Name)
		}
	}

	image.projects(g.stock.Containers)

	if len(variants) == 0 {
		image.Unread = "its layers could not be told apart"
	}

	return image, variants, nil
}

// is tells whether a service of a swarm means this image. It names the tag and the hash together.
func (i *Image) is(given string) bool {
	_, digest, hashed := strings.Cut(given, "@")

	return Means(given, i.ID, i.Names) ||
		hashed && slices.ContainsFunc(i.Digests, func(own string) bool { return strings.HasSuffix(own, "@"+digest) })
}

// projects adds the projects of the containers that use the image to its own.
func (i *Image) projects(containers []*Container) {
	for _, container := range containers {
		if (container.Image == i.ID || container.Holds(i)) && container.Project != "" && !slices.Contains(i.Projects, container.Project) {
			i.Projects = append(i.Projects, container.Project)
		}
	}

	slices.Sort(i.Projects)
}

// arrived finds the last moment at which the image is known to have come to this daemon. The date in an image is that of
// its maker, who can set it: builds that have to give the same result twice take a round second, often years ago. So a date
// without a fraction, or before a step below it, says nothing. A build and a name are noted by the daemon itself.
func (g *gatherer) arrived(image *Image, details *engine.Image, variants []described) time.Time {
	latest := g.seen[image.ID]
	moments := []time.Time{image.Tagged}

	created, err := time.Parse(time.RFC3339Nano, details.Created)
	below := slices.ContainsFunc(variants, func(variant described) bool {
		return slices.ContainsFunc(variant.steps, func(step engine.Step) bool { return step.Created > created.Unix()+1 })
	})

	if err == nil && !below {
		moments = append(moments, created)
	}

	for _, build := range details.Identity.Build {
		latest = later(latest, build.CreatedAt)
	}

	for _, moment := range moments {
		if moment.Nanosecond() != 0 && moment.Unix() > firstRelease {
			latest = later(latest, moment)
		}
	}

	return latest
}

func later(first, second time.Time) time.Time {
	if second.After(first) {
		return second
	}

	return first
}

func (g *gatherer) origin(image *Image, details *engine.Image) Origin {
	switch {
	case len(details.Identity.Pull) > 0:
		return Pulled
	case len(details.Identity.Build) > 0:
		return Built
	case g.stock.Containerd:
		return Unknown
	case len(image.Digests) > 0:
		return Pulled
	default:
		return Built
	}
}

func newImage(summary *engine.ImageSummary) *Image {
	image := &Image{
		ID: summary.ID, Parent: summary.ParentID, Created: time.Unix(summary.Created, 0),
		Claimed: summary.Containers, Size: max(summary.Size, 0),
	}

	for _, name := range slices.Concat(summary.RepoTags, summary.RepoDigests) {
		_, _, hashed := strings.Cut(name, "@")

		switch {
		case strings.HasPrefix(name, LeftoverRepository):
			if !hashed {
				image.Leftover = name
			}
		case strings.Contains(name, noName), slices.Contains(image.Digests, name):
		case hashed:
			image.Digests = append(image.Digests, name)
		default:
			image.Names = append(image.Names, name)
		}
	}

	if name := project(summary.Labels); name != "" {
		image.Projects = append(image.Projects, name)
	}

	return image
}

// platforms lists the platforms of an image whose content is here, or nothing in particular for the one of the daemon.
func (g *gatherer) platforms(summary *engine.ImageSummary) []*engine.Platform {
	var platforms []*engine.Platform

	if g.daemon.KnowsPlatforms() {
		for _, manifest := range summary.Manifests {
			if manifest.Kind == kindImage && manifest.Available && manifest.Descriptor.Platform != nil {
				platforms = append(platforms, manifest.Descriptor.Platform)
			}
		}
	}

	if len(platforms) == 0 {
		return []*engine.Platform{nil}
	}

	return platforms
}

// variants describes the layers of an image, for each platform whose content is here.
func (g *gatherer) variants(ctx context.Context, summary *engine.ImageSummary) (engine.Image, []described, error) {
	var (
		first    engine.Image
		variants []described
	)

	for index, platform := range g.platforms(summary) {
		details, err := g.daemon.Image(ctx, summary.ID, platform)
		if err != nil {
			return first, nil, fmt.Errorf("read a variant: %w", err)
		}

		if index == 0 {
			first = details
		}

		steps, err := g.daemon.History(ctx, summary.ID, platform)
		if err != nil {
			return first, nil, fmt.Errorf("read a variant: %w", err)
		}

		made := madeBy(details.RootFS.Layers, steps)
		if made == nil {
			return first, nil, nil
		}

		variants = append(variants, described{names: details.RootFS.Layers, steps: made})
	}

	return first, variants, nil
}

func (g *gatherer) stack(image string, variant described) {
	layers := make([]*layer, len(variant.names))

	for index, name := range chain(variant.names) {
		if g.layers[name] == nil {
			g.layers[name] = &layer{
				content: variant.names[index], index: index, images: make(map[string]bool),
				unpacked: variant.steps[index].Size, step: variant.steps[index].CreatedBy,
			}
			if index > 0 {
				g.layers[name].below = layers[index-1]
			}
		}

		layers[index] = g.layers[name]
		layers[index].images[image] = true
	}
}

// goneImages looks for containers whose image is not listed any more. They still hold its layers.
func (g *gatherer) goneImages(summaries []engine.ContainerSummary) {
	for index := range summaries {
		summary := &summaries[index]
		known := slices.ContainsFunc(g.stock.Images, func(image *Image) bool { return image.ID == summary.ImageID })
		held := summary.SizeRootFs - summary.SizeRw

		if known || held <= 0 {
			continue
		}

		container := newContainer(summary)
		g.stock.Assets = append(g.stock.Assets,
			&Asset{Part: PartImages, Size: held, Holders: []Key{{KindContainer, container.ID}}, Maybe: true})
		g.skipf("up to %s that the container %s holds of an image that is gone", plain.Size(held), plain.Text(container.Name))
	}
}

func (g *gatherer) others(ctx context.Context) error {
	if g.stock.Containerd && !g.daemon.KnowsVariants() {
		g.skipf("what images have for other platforms than that of the daemon, which this version of Docker does not tell")
	}

	unsized := 0

	for _, entry := range g.stock.Records {
		if entry.Unsized {
			unsized++
		}
	}

	if unsized > 0 {
		g.skipf("%s of images that are gone, which the build cache holds and for which Docker gives no full size",
			plain.Count(unsized, "layer"))
	}

	plugins, err := g.daemon.Plugins(ctx)
	if err != nil {
		return fmt.Errorf("look at the plugins: %w", err)
	}

	if plugins > 0 {
		g.skipf("the files of %s", plain.Count(plugins, "plugin"))
	}

	return nil
}

func imageKeys(images map[string]bool) []Key {
	keys := make([]Key, 0, len(images))
	for _, id := range slices.Sorted(maps.Keys(images)) {
		keys = append(keys, Key{KindImage, id})
	}

	return keys
}
