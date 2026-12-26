package report

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/umpty/layerdust/internal/plain"
	"github.com/umpty/layerdust/internal/stock"
	"github.com/umpty/layerdust/internal/verdict"
)

// Find returns the entries that a name means: an image, a container and a volume can share one.
func (v *View) Find(name string) []*Entry {
	keys := make(map[stock.Key]bool)

	for _, image := range v.Stock.FindImages(name) {
		keys[stock.Key{Kind: stock.KindImage, ID: image.ID}] = true
	}

	for _, container := range v.Stock.FindContainers(name) {
		keys[stock.Key{Kind: stock.KindContainer, ID: container.ID}] = true
	}

	for _, volume := range v.Stock.FindVolumes(name) {
		keys[stock.Key{Kind: stock.KindVolume, ID: volume.Name}] = true
	}

	return slices.DeleteFunc(v.Entries(""), func(entry *Entry) bool {
		return !keys[stock.Key{Kind: entry.Kind, ID: entry.ID}]
	})
}

// Why explains entries.
func (v *View) Why(entries []*Entry) string {
	texts := make([]string, 0, len(entries))
	for _, entry := range entries {
		texts = append(texts, v.explain(entry))
	}

	return strings.Join(texts, "\n")
}

func (v *View) explain(entry *Entry) string {
	facts := newTable()
	facts.row(string(entry.Kind), plain.Text(entry.Name))

	if entry.Kind != stock.KindVolume {
		facts.row("id", plain.ShortID(entry.ID))
	}

	for _, name := range entry.Names {
		if name != entry.Name {
			facts.row("also", plain.Text(name))
		}
	}

	facts.row("size", takes(entry.Size, entry.UpTo))

	v.whyKind(facts, entry)

	facts.row("frees", Span(stock.Range{Low: entry.FreesAtLeast, High: entry.FreesAtMost}))

	for _, name := range entry.Projects {
		facts.row("project", plain.Text(name))
	}

	facts.row("made", v.ago(entry.Created))
	facts.row("last used", v.ago(entry.LastUsed))
	facts.row("verdict", string(entry.Verdict)+": "+entry.Reason)

	switch entry.Verdict {
	case verdict.ByName:
		facts.row("remove", fmt.Sprintf("layerdust clean%s --%s %s", v.Options, entry.Kind, removable(entry)))
	case verdict.Unneeded:
		facts.row("remove", "layerdust clean"+v.Options)
	case verdict.InUse:
	}

	return facts.String()
}

func (v *View) whyKind(facts *table, entry *Entry) {
	switch entry.Kind {
	case stock.KindImage:
		v.whyImage(facts, entry)
	case stock.KindContainer:
		v.whyContainer(facts, entry)
	case stock.KindVolume, stock.KindRecord:
	}
}

func (v *View) ago(moment *time.Time) string {
	if moment == nil {
		return unknown
	}

	return plain.Ago(*moment, v.Stock.Taken)
}

// removable is a name that means this object and nothing else, also when a shell reads it.
func removable(entry *Entry) string {
	if entry.Kind == stock.KindVolume || len(entry.Names) == 1 {
		return plain.Quote(entry.Name)
	}

	return plain.ShortID(entry.ID)
}

func (v *View) whyImage(facts *table, entry *Entry) {
	image := v.Stock.FindImages(entry.ID)[0]

	if v.Stock.Containerd {
		facts.row("", "with the archives it was pulled or built as")
	}

	held := v.sharedWith(image.ID)
	if len(held) > 0 {
		facts.row("shares with", strings.Join(held, ", "))
	}

	if held := v.cached(image.ID); held != "" {
		facts.row("", held)
	}

	if !image.Tagged.IsZero() {
		facts.row("named", plain.Ago(image.Tagged, v.Stock.Taken))
	}

	for _, user := range v.Stock.Users(image) {
		how := "used by"
		if user.Image != image.ID {
			how = "mounted by"
		}

		facts.row(how, plain.Text(user.Name)+" ("+plain.Text(user.State)+")")
	}

	for _, name := range image.Services {
		facts.row("wanted by", "service "+plain.Text(name))
	}
}

// sharedWith names the images that have a layer in common with this one.
func (v *View) sharedWith(id string) []string {
	const most = 5

	key := stock.Key{Kind: stock.KindImage, ID: id}
	others := make(map[string]bool)

	for _, asset := range v.Stock.Assets {
		if asset.Size > 0 && slices.Contains(asset.Holders, key) {
			for _, holder := range asset.Holders {
				others[holder.ID] = holder.Kind == stock.KindImage && holder != key
			}
		}
	}

	names := make([]string, 0, len(others))

	for _, other := range v.Stock.Images {
		if others[other.ID] && !v.step(other) {
			names = append(names, plain.Text(other.Title()))
		}
	}

	slices.Sort(names)

	if len(names) > most {
		names = append(names[:most], fmt.Sprintf("%d others", len(names)-most))
	}

	return names
}

// cached says whether removing an image leaves layers behind in the build cache.
func (v *View) cached(id string) string {
	key := stock.Key{Kind: stock.KindImage, ID: id}
	isRecord := func(holder stock.Key) bool { return holder.Kind == stock.KindRecord }
	answer := ""

	for _, asset := range v.Stock.Assets {
		if asset.Size == 0 || !slices.Contains(asset.Holders, key) {
			continue
		}

		if slices.ContainsFunc(asset.Holders, isRecord) {
			return "build cache holds layers of it too"
		}

		if slices.ContainsFunc(asset.Doubt, isRecord) {
			answer = "build cache may hold layers of it too"
		}
	}

	return answer
}

func (v *View) whyContainer(facts *table, entry *Entry) {
	container := v.Stock.FindContainers(entry.ID)[0]
	limit := "without a limit"

	if container.Log.Limited {
		limit = "with a limit"
	}

	log := plain.Size(container.Log.Size)

	switch {
	case container.Log.Unread != "":
		log = "unknown"
	case container.Log.Partial:
		log = "more than " + log
	}

	facts.row("own layer", takes(container.Size, container.Apparent))
	facts.row("log", log+", "+plain.Text(container.Log.Driver)+" "+limit)
	facts.row("image", plain.Text(container.ImageName))

	for _, name := range container.Volumes {
		facts.row("volume", plain.Text(name))
	}
}
