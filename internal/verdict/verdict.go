// Package verdict decides what is certainly not needed, what only its owner can decide about, and what is in use.
package verdict

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/umpty/layerdust/internal/plain"
	"github.com/umpty/layerdust/internal/stock"
)

// Verdict is what may happen to an object.
type Verdict string

const (
	// Unneeded is certainly not needed any more, and goes without being named.
	Unneeded Verdict = "not needed"
	// ByName may be needed, and goes only when it is named.
	ByName Verdict = "by name"
	// InUse cannot go now.
	InUse Verdict = "in use"
)

// Rules say when something is old enough.
type Rules struct {
	// ImageAge is how old an image without a name has to be.
	ImageAge time.Duration
	// CacheAge is how long build cache has to be unused.
	CacheAge time.Duration
}

// Judgement is a verdict with its reason.
type Judgement struct {
	// Verdict is what may happen.
	Verdict Verdict
	// Reason says why, in words that are safe to print.
	Reason string
}

// Judge gives a verdict on everything.
func Judge(taken *stock.Stock, rules Rules) map[stock.Key]Judgement {
	judge := &judge{
		stock: taken, rules: rules,
		found:    make(map[stock.Key]Judgement),
		children: make(map[string][]string),
		running:  make(map[string]bool),
	}

	images := make(map[string]*stock.Image, len(taken.Images))

	for _, image := range taken.Images {
		images[image.ID] = image
		judge.children[image.Parent] = append(judge.children[image.Parent], image.ID)
	}

	for _, container := range taken.Containers {
		if container.Project != "" && container.Running() {
			judge.running[container.Project] = true
		}
	}

	for _, container := range taken.Containers {
		judge.found[stock.Key{Kind: stock.KindContainer, ID: container.ID}] = judge.container(container)
	}

	for _, volume := range taken.Volumes {
		judge.found[stock.Key{Kind: stock.KindVolume, ID: volume.Name}] = judge.volume(volume)
	}

	for _, image := range taken.Images {
		judge.image(image, images, 0)
	}

	gone := make(map[stock.Key]bool)

	for key, judgement := range judge.found {
		gone[key] = key.Kind == stock.KindImage && judgement.Verdict == Unneeded
	}

	maps.Copy(judge.found, Cache(taken, rules, gone))

	return judge.found
}

type judge struct {
	stock    *stock.Stock
	rules    Rules
	found    map[stock.Key]Judgement
	children map[string][]string
	running  map[string]bool
}

func (j *judge) container(container *stock.Container) Judgement {
	if container.Running() {
		return Judgement{InUse, plain.Text(container.State)}
	}

	used := container.LastUsed(j.stock.Taken)
	if used.IsZero() {
		return Judgement{ByName, "never started, made " + plain.Ago(container.Created, j.stock.Taken)}
	}

	return Judgement{ByName, "stopped " + plain.Ago(used, j.stock.Taken) + ", can be started again"}
}

func (j *judge) volume(volume *stock.Volume) Judgement {
	if len(volume.Containers) > 0 {
		names := make([]string, 0, len(volume.Containers))

		for _, container := range j.stock.Containers {
			for _, id := range volume.Containers {
				if container.ID == id {
					names = append(names, container.Name)
				}
			}
		}

		return Judgement{InUse, "mounted by " + list(names)}
	}

	if volume.Claimed > 0 {
		return Judgement{InUse, "mounted by a container"}
	}

	return Judgement{ByName, "no container, " + j.content(volume)}
}

func (j *judge) content(volume *stock.Volume) string {
	switch {
	case len(volume.Services) > 0:
		return "but wanted by the service " + list(volume.Services)
	case volume.Elsewhere:
		return "its data is elsewhere"
	case strings.HasPrefix(volume.Name, "buildx_buildkit_"):
		return "the cache of another builder"
	case volume.Anonymous:
		return "anonymous, may hold data"
	case volume.Project != "" && !j.running[volume.Project]:
		return "its project is down, may hold data"
	default:
		return "may hold data"
	}
}

// image judges the images made from this one first, because it cannot go before them.
func (j *judge) image(image *stock.Image, images map[string]*stock.Image, depth int) Judgement {
	key := stock.Key{Kind: stock.KindImage, ID: image.ID}
	if known, done := j.found[key]; done {
		return known
	}

	judgement := j.ownImage(image)

	for _, id := range j.children[image.ID] {
		if judgement.Verdict == InUse || depth > len(images) {
			break
		}

		if child := j.image(images[id], images, depth+1); child.Verdict != Unneeded || judgement.Verdict != Unneeded {
			judgement = Judgement{InUse, "the image " + plain.Short(images[id].Title()) + " is made from it"}
		}
	}

	j.found[key] = judgement

	return judgement
}

func (j *judge) ownImage(image *stock.Image) Judgement {
	if users := j.stock.Users(image); len(users) > 0 {
		names := make([]string, 0, len(users))
		state := " (stopped)"

		for _, user := range users {
			names = append(names, user.Name)

			if user.Running() {
				state = ""
			}
		}

		return Judgement{InUse, "used by " + list(names) + state}
	}

	if image.Claimed > 0 {
		return Judgement{InUse, "used by a container"}
	}

	if len(image.Services) > 0 {
		return Judgement{ByName, "no container, but wanted by the service " + list(image.Services)}
	}

	if len(image.Names) > 0 {
		return Judgement{ByName, "no container, " + origin(image)}
	}

	if len(image.Digests) > 0 {
		return Judgement{ByName, "no container, pulled by its hash, which a file may ask for"}
	}

	if image.Arrived.IsZero() {
		return Judgement{ByName, "no name and no container, but since when it is here is unknown"}
	}

	if j.stock.Taken.Sub(image.Arrived) < j.rules.ImageAge {
		return Judgement{ByName, "no name and no container, but made " + plain.Ago(image.Arrived, j.stock.Taken)}
	}

	return Judgement{Unneeded, "no name, no container, nothing is made from it"}
}

func origin(image *stock.Image) string {
	switch image.Origin {
	case stock.Built:
		if len(image.Projects) > 0 {
			return "built here for " + list(image.Projects)
		}

		return "built here"
	case stock.Pulled:
		return "known to a registry"
	case stock.Unknown:
	}

	return "origin unknown"
}

// Cutoff is the moment since when build cache must not have been used.
func (r Rules) Cutoff(now time.Time) time.Time {
	return now.Add(-r.CacheAge).Truncate(time.Second)
}

// Cache judges the build cache for a run in which the given images go. It cannot be judged apart from them, because
// outside the store of containerd a piece that an image has too takes no space of its own.
func Cache(taken *stock.Stock, rules Rules, gone map[stock.Key]bool) map[stock.Key]Judgement {
	// The daemon is asked in whole seconds, rounded to its side. What was used in that last second stays, and is not promised.
	cache := &cache{
		stock: taken, cutoff: rules.Cutoff(taken.Taken).Add(-time.Second), kept: kept(taken, gone),
		above: make(map[string][]*stock.Record), found: make(map[stock.Key]Judgement, len(taken.Records)),
	}

	for _, record := range taken.Records {
		for _, parent := range record.Parents {
			cache.above[parent] = append(cache.above[parent], record)
		}
	}

	for _, record := range taken.Records {
		cache.judge(record, 0)
	}

	return cache.found
}

func kept(taken *stock.Stock, gone map[stock.Key]bool) map[string]bool {
	kept := make(map[string]bool)
	if taken.Containerd {
		return kept
	}

	for _, record := range taken.Records {
		kept[record.ID] = record.Shared
	}

	for _, asset := range taken.Assets {
		if slices.ContainsFunc(asset.Holders, func(holder stock.Key) bool {
			return holder.Kind != stock.KindRecord && !gone[holder]
		}) {
			continue
		}

		for _, holder := range asset.Holders {
			if holder.Kind == stock.KindRecord {
				kept[holder.ID] = false
			}
		}
	}

	return kept
}

type cache struct {
	stock  *stock.Stock
	cutoff time.Time
	kept   map[string]bool
	above  map[string][]*stock.Record
	found  map[stock.Key]Judgement
}

func (c *cache) judge(record *stock.Record, depth int) Judgement {
	key := stock.Key{Kind: stock.KindRecord, ID: record.ID}
	if known, done := c.found[key]; done {
		return known
	}

	judgement := c.alone(record)

	for _, above := range c.above[record.ID] {
		if judgement.Verdict == Unneeded && (depth > len(c.stock.Records) || c.judge(above, depth+1).Verdict != Unneeded) {
			judgement = Judgement{ByName, "newer cache is made on it"}
		}
	}

	c.found[key] = judgement

	return judgement
}

func (c *cache) alone(record *stock.Record) Judgement {
	switch {
	case record.InUse:
		return Judgement{InUse, "a build uses it"}
	case !record.Used.Before(c.cutoff):
		return Judgement{ByName, "used " + plain.Ago(record.Used, c.stock.Taken)}
	case c.kept[record.ID]:
		return Judgement{ByName, "an image has it too"}
	default:
		return Judgement{Unneeded, "not used since " + c.cutoff.Format(time.DateOnly)}
	}
}

// list writes the first names and counts the others.
func list(names []string) string {
	const most = 2

	switch {
	case len(names) == 0:
		return "nothing"
	case len(names) == 1:
		return plain.Short(names[0])
	case len(names) == most:
		return plain.Short(names[0]) + " and " + plain.Short(names[1])
	default:
		return fmt.Sprintf("%s and %d others", plain.Short(names[0]), len(names)-1)
	}
}
