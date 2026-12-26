package report

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/umpty/layerdust/internal/plain"
	"github.com/umpty/layerdust/internal/plan"
	"github.com/umpty/layerdust/internal/stock"
	"github.com/umpty/layerdust/internal/verdict"
)

// Entry is one object in a list. It is also the form in which programs get it.
type Entry struct {
	// Kind is image, container, volume or cache.
	Kind stock.Kind `json:"kind"`
	// ID names the object. Build cache is listed in groups, which have none.
	ID string `json:"id,omitempty"`
	// Name is what a person calls it.
	Name string `json:"name"`
	// Names are all names of an image.
	Names []string `json:"names,omitempty"`
	// Projects are those that it belongs to.
	Projects []string `json:"projects,omitempty"`
	// Size is what it takes, with what it shares.
	Size int64 `json:"size"`
	// FreesAtLeast is what surely comes free when only this goes.
	FreesAtLeast int64 `json:"frees_at_least"`
	// FreesAtMost is what comes free at most when only this goes.
	FreesAtMost int64 `json:"frees_at_most"`
	// LogSize is the part of Size that is the log of a container.
	LogSize int64 `json:"log_size,omitempty"`
	// LogPartial tells that the log takes more than that, because not all of it was read.
	LogPartial bool `json:"log_partial,omitempty"`
	// LogUnlimited tells that the log of a container grows without a limit.
	LogUnlimited bool `json:"log_unlimited,omitempty"`
	// Count is the number of pieces in a group of build cache.
	Count int `json:"count,omitempty"`
	// Created is when it was made.
	Created *time.Time `json:"created,omitempty"`
	// LastUsed is when it was last used, when that is known.
	LastUsed *time.Time `json:"last_used,omitempty"`
	// Verdict is what may happen to it.
	Verdict verdict.Verdict `json:"verdict"`
	// Reason says why.
	Reason string `json:"reason"`
	// Pullable is what the registry said, when it was asked.
	Pullable *bool `json:"pullable,omitempty"`
}

// Entries lists all objects, or those of one kind, the largest gain first.
func (v *View) Entries(kind stock.Kind) []*Entry {
	var entries []*Entry

	if kind == "" || kind == stock.KindImage {
		entries = append(entries, v.images()...)
	}

	if kind == "" || kind == stock.KindContainer {
		entries = append(entries, v.containers()...)
	}

	if kind == "" || kind == stock.KindVolume {
		entries = append(entries, v.volumes()...)
	}

	if kind == "" || kind == stock.KindRecord {
		entries = append(entries, v.records()...)
	}

	slices.SortStableFunc(entries, func(first, second *Entry) int {
		return cmp.Or(cmp.Compare(second.FreesAtMost, first.FreesAtMost), cmp.Compare(second.Size, first.Size),
			cmp.Compare(first.Name, second.Name))
	})

	return entries
}

func (v *View) entry(key stock.Key, name string, amount int64) *Entry {
	freed := v.Stock.Freed(map[stock.Key]bool{key: true})

	return &Entry{
		Kind: key.Kind, ID: key.ID, Name: name, Size: amount, FreesAtLeast: freed.Low, FreesAtMost: freed.High,
		Verdict: v.Found[key].Verdict, Reason: v.Found[key].Reason,
	}
}

func (v *View) images() []*Entry {
	entries := make([]*Entry, 0, len(v.Stock.Images))

	for _, image := range v.Stock.Images {
		if v.step(image) {
			continue
		}

		entry := v.entry(stock.Key{Kind: stock.KindImage, ID: image.ID}, image.Title(), image.Size)
		entry.Names = image.Names
		entry.Projects = image.Projects
		entry.Created = when(image.Created)

		for _, user := range v.Stock.Users(image.ID) {
			if used := user.LastUsed(v.Stock.Taken); entry.LastUsed == nil || used.After(*entry.LastUsed) {
				entry.LastUsed = when(used)
			}
		}

		if pullable, asked := v.Registry[image.ID]; asked {
			entry.Pullable = &pullable
			entry.Reason += map[bool]string{true: ", can be pulled again", false: ", cannot be pulled again"}[pullable]
		}

		entries = append(entries, entry)
	}

	return entries
}

func (v *View) containers() []*Entry {
	entries := make([]*Entry, 0, len(v.Stock.Containers))

	for _, container := range v.Stock.Containers {
		entry := v.entry(stock.Key{Kind: stock.KindContainer, ID: container.ID}, container.Name,
			container.Size+container.Log.Size)
		entry.Created = when(container.Created)
		entry.LastUsed = when(container.LastUsed(v.Stock.Taken))
		entry.LogSize = container.Log.Size
		entry.LogUnlimited = !container.Log.Limited
		entry.LogPartial = container.Log.Open()

		if container.Project != "" {
			entry.Projects = []string{container.Project}
		}

		if container.Log.Size > container.Size && entry.LogUnlimited {
			entry.Reason += ", log without a limit"
		}

		entries = append(entries, entry)
	}

	return entries
}

func (v *View) volumes() []*Entry {
	entries := make([]*Entry, 0, len(v.Stock.Volumes))

	for _, volume := range v.Stock.Volumes {
		entry := v.entry(stock.Key{Kind: stock.KindVolume, ID: volume.Name}, volume.Name, volume.Size)
		entry.Created = when(volume.Created)

		if volume.Project != "" {
			entry.Projects = []string{volume.Project}
		}

		for _, id := range volume.Containers {
			for _, container := range v.Stock.FindContainers(id) {
				if used := container.LastUsed(v.Stock.Taken); entry.LastUsed == nil || used.After(*entry.LastUsed) {
					entry.LastUsed = when(used)
				}
			}
		}

		entries = append(entries, entry)
	}

	return entries
}

// records lists the build cache in groups, because nobody knows its pieces by name.
func (v *View) records() []*Entry {
	type group struct {
		name    string
		verdict verdict.Verdict
	}

	members := make(map[group][]*stock.Record)

	for _, record := range v.Stock.Records {
		key := group{sort(record.Type), v.Found[stock.Key{Kind: stock.KindRecord, ID: record.ID}].Verdict}
		members[key] = append(members[key], record)
	}

	entries := make([]*Entry, 0, len(members))

	for key, records := range members {
		gone := make(map[stock.Key]bool, len(records))
		newest := records[0]
		entry := &Entry{Kind: stock.KindRecord, Name: key.name, Verdict: key.verdict, Count: len(records)}

		for _, record := range records {
			gone[stock.Key{Kind: stock.KindRecord, ID: record.ID}] = true
			entry.Size += record.Size

			if record.Used.After(newest.Used) {
				newest = record
			}
		}

		freed := v.Stock.Freed(gone)
		entry.FreesAtLeast, entry.FreesAtMost = freed.Low, freed.High
		entry.LastUsed = when(newest.Used)
		entry.Reason = v.Found[stock.Key{Kind: stock.KindRecord, ID: newest.ID}].Reason
		entries = append(entries, entry)
	}

	return entries
}

func sort(kind string) string {
	switch {
	case kind == "regular":
		return "build steps"
	case kind == "exec.cachemount":
		return "cache mounts of builds"
	case strings.HasPrefix(kind, "source."):
		return "files sent to builds"
	default:
		return "other build cache"
	}
}

func when(moment time.Time) *time.Time {
	if moment.Unix() <= 0 {
		return nil
	}

	moment = moment.UTC()

	return &moment
}

// List writes objects as a table.
func (v *View) List(entries []*Entry) string {
	rows := newTable()
	rows.row("    FREES", "     SIZE", "KIND", "NAME", "PROJECT", "LAST USED", "VERDICT", "WHY")

	for _, entry := range entries {
		frees := size(entry.FreesAtMost)
		if entry.FreesAtLeast < entry.FreesAtMost && plain.Size(entry.FreesAtLeast) != plain.Size(entry.FreesAtMost) {
			frees = "<" + size(entry.FreesAtMost)[1:]
		}

		if entry.LogPartial {
			frees = ">" + size(entry.FreesAtLeast)[1:]
		}

		used := unknown
		if entry.LastUsed != nil {
			used = plain.Ago(*entry.LastUsed, v.Stock.Taken)
		} else if entry.Kind == stock.KindContainer {
			used = "never"
		}

		name := plain.Name(entry.Name)
		if len(entry.Names) > 1 {
			name += " +" + strings.TrimSpace(count(len(entry.Names)-1))
		}

		rows.row(frees, size(entry.Size), string(entry.Kind), name, project(entry.Projects), used, string(entry.Verdict),
			entry.Reason)
	}

	return v.Head() + "\n" + rows.String() + v.Unmeasured()
}

func project(names []string) string {
	switch len(names) {
	case 0:
		return "-"
	case 1:
		return plain.Text(names[0])
	default:
		return plain.Text(names[0]) + " and others"
	}
}

// Plan writes what a run would remove.
func (v *View) Plan(planned *plan.Plan) string {
	if len(planned.Items) == 0 {
		return v.Head() + "\nNothing to remove.\n"
	}

	rows := newTable()
	rows.row("                 FREES", "KIND", "NAME", "WHY")

	for _, item := range planned.Items {
		name := plain.Text(item.Title)
		if item.Key.Kind == stock.KindRecord {
			name = plain.Count(len(item.Records), "piece")
		}

		rows.row(fmt.Sprintf("%22s", v.more(item)+Span(planned.Alone(item))), string(item.Key.Kind), name, item.Reason)

		for _, other := range item.Names {
			if other != item.Title && item.OnlyName == "" {
				rows.row("", "", plain.Text(other), "its other name")
			}
		}
	}

	more := ""
	for _, item := range planned.Items {
		more = cmp.Or(more, v.more(item))
	}

	text := v.Head() + "\n" + rows.String() + "\nTogether: " + more + Span(planned.Freed) + unsized(planned) + "\n"
	if v.stays(planned) {
		along := "--cache --cache-age 0"
		if planned == v.Unneeded {
			along = "--cache-age 0"
		}

		text += "Build cache that stays holds layers of these images too. To take it along: " + along + "\n"
	}

	return text
}

// more is what to put before the size of a container whose log is longer than what was read of it.
func (v *View) more(item *plan.Item) string {
	for _, container := range v.Stock.Containers {
		if item.Key.Kind == stock.KindContainer && container.ID == item.Key.ID && container.Log.Open() {
			return "more than "
		}
	}

	return ""
}

// stays tells whether layers of the planned images stay on the disk, because of build cache outside the plan.
func (v *View) stays(planned *plan.Plan) bool {
	gone := make(map[stock.Key]bool)

	for _, item := range planned.Items {
		gone[item.Key] = item.OnlyName == ""

		for _, id := range item.Records {
			gone[stock.Key{Kind: stock.KindRecord, ID: id}] = true
		}
	}

	return slices.ContainsFunc(v.Stock.Assets, func(asset *stock.Asset) bool {
		images, stays := false, false

		for _, holder := range slices.Concat(asset.Holders, asset.Doubt) {
			images = images || gone[holder] && holder.Kind == stock.KindImage
			if !gone[holder] {
				if holder.Kind != stock.KindRecord {
					return false
				}

				stays = true
			}
		}

		return asset.Size > 0 && images && stays
	})
}
