// Package report writes what was found, for people and for programs.
package report

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/umpty/layerdust/internal/engine"
	"github.com/umpty/layerdust/internal/plain"
	"github.com/umpty/layerdust/internal/plan"
	"github.com/umpty/layerdust/internal/stock"
	"github.com/umpty/layerdust/internal/verdict"
)

const (
	padding   = 2
	noProject = "no project"
	several   = "shared by projects"
	unknown   = "unknown"
	upTo      = "up to "
	wide      = 15
)

// View is everything a report is made from.
type View struct {
	// Daemon is where it was read.
	Daemon *engine.Daemon
	// Stock is what is there.
	Stock *stock.Stock
	// Found are the verdicts.
	Found map[stock.Key]verdict.Judgement
	// Unneeded is the plan without any names.
	Unneeded *plan.Plan
	// Registry holds what the registries said about images, by their ID, when they were asked.
	Registry map[string]plan.Answer
	// Options are what the user has to add to a command to reach the same daemon.
	Options string
}

type table struct {
	text   strings.Builder
	writer *tabwriter.Writer
}

func newTable() *table {
	made := &table{}
	made.writer = tabwriter.NewWriter(&made.text, 0, 0, padding, ' ', 0)

	return made
}

func (t *table) row(cells ...string) {
	//nolint:errcheck // it writes to memory
	_, _ = fmt.Fprintln(t.writer, strings.Join(cells, "\t"))
}

func (t *table) String() string {
	//nolint:errcheck // it writes to memory
	_ = t.writer.Flush()

	lines := strings.Split(t.text.String(), "\n")
	for index, line := range lines {
		lines[index] = strings.TrimRight(line, " ")
	}

	return strings.Join(lines, "\n")
}

// size writes a size to the right of a column of nine.
func size(mark string, bytes int64) string { return fmt.Sprintf("%9s", mark+plain.Size(bytes)) }

// Span writes an amount that is known between two limits.
func Span(amount stock.Range) string {
	low, high := plain.Size(amount.Low), plain.Size(amount.High)

	switch {
	case low == high:
		return high
	case amount.Low == 0:
		return upTo + high
	default:
		return low + " to " + high
	}
}

// Head says which daemon it is about.
func (v *View) Head() string {
	store := v.Daemon.Info.Driver
	if v.Stock.Containerd {
		store += " in containerd"
	}

	return fmt.Sprintf("Docker %s, %s, %s\n", plain.Text(v.Daemon.Info.ServerVersion), plain.Text(store),
		plain.Text(v.Daemon.Address))
}

// takes writes a size, of which nothing is certain when it is an upper limit.
func takes(bytes int64, limited bool) string {
	low := map[bool]int64{false: bytes}[limited]

	return Span(stock.Range{Low: low, High: bytes})
}

// right writes a cell to the right of a column that has room for a limit.
func right(cell string) string { return fmt.Sprintf("%*s", wide, cell) }

// Overview says what takes the space, by kind and by project.
func (v *View) Overview() string {
	kinds := newTable()
	kinds.row(right("SIZE"), "WHAT", "COUNT")

	for _, kind := range []struct {
		part  stock.Part
		count int
	}{
		{stock.PartImages, v.titled()},
		{stock.PartContainers, len(v.Stock.Containers)},
		{stock.PartLogs, len(v.Stock.Containers)},
		{stock.PartVolumes, len(v.Stock.Volumes)},
		{stock.PartCache, len(v.Stock.Records)},
	} {
		kinds.row(right(takes(v.Stock.PartSize(kind.part), v.Stock.UpTo(kind.part))), string(kind.part), count(kind.count))
	}

	kinds.row(right(takes(v.Stock.Total(), v.Stock.UpTo(""))), "together")

	projects := newTable()
	projects.row(right("SIZE"), "PROJECT", "STATE")

	for _, project := range v.Projects() {
		projects.row(right(takes(project.Size, project.UpTo)), plain.Short(project.Name), project.State)
	}

	text := v.Head() + "\n" + kinds.String() + "\n" + projects.String() + "\n"

	if len(v.Unneeded.Items) == 0 {
		return text + "Nothing is certainly not needed.\n" + v.Unmeasured()
	}

	return text + "Certainly not needed: " + Span(v.Unneeded.Freed) + unsized(planned(v.Unneeded)) +
		". To see and remove it: layerdust clean" + v.Options + "\n" + v.Unmeasured()
}

func (v *View) titled() int {
	total := 0

	for _, image := range v.Stock.Images {
		if !v.step(image) {
			total++
		}
	}

	return total
}

// step tells whether an image is only a step that the classic builder left below another.
func (v *View) step(image *stock.Image) bool {
	return len(image.Names)+len(image.Digests) == 0 &&
		slices.ContainsFunc(v.Stock.Images, func(other *stock.Image) bool { return other.Parent == image.ID })
}

func count(number int) string { return fmt.Sprintf("%5d", number) }

// Unmeasured names what is not in the sizes.
func (v *View) Unmeasured() string {
	if len(v.Stock.Unmeasured) == 0 {
		return ""
	}

	return "\nNot in these sizes:\n  " + strings.Join(v.Stock.Unmeasured, "\n  ") + "\n"
}

// Project is a group of objects that belong together.
type Project struct {
	// Name is that of the project.
	Name string `json:"name"`
	// State is running, stopped or down.
	State string `json:"state"`
	// Size is what only this project holds.
	Size int64 `json:"size"`
	// UpTo tells that Size is an upper limit.
	UpTo bool `json:"up_to,omitempty"`
}

// Projects divides everything but the build cache over the projects, the largest first.
func (v *View) Projects() []Project {
	owners := v.owners()
	sizes := make(map[string]int64)
	limits := make(map[string]bool)

	for _, asset := range v.Stock.Assets {
		if asset.Part != stock.PartCache && !asset.Maybe {
			name := owner(asset, owners)
			sizes[name] += asset.Size
			limits[name] = limits[name] || asset.Apparent && asset.Size > 0
		}
	}

	states := v.states()
	projects := make([]Project, 0, len(sizes))

	for name, state := range states {
		projects = append(projects, Project{Name: name, State: state, Size: sizes[name], UpTo: limits[name]})
	}

	slices.SortFunc(projects, func(first, second Project) int {
		return cmp.Or(cmp.Compare(second.Size, first.Size), cmp.Compare(first.Name, second.Name))
	})

	for _, rest := range []string{several, noProject} {
		if sizes[rest] > 0 {
			projects = append(projects, Project{Name: rest, Size: sizes[rest], UpTo: limits[rest]})
		}
	}

	return projects
}

// owner is the project that holds a piece of disk.
func owner(asset *stock.Asset, owners map[stock.Key][]string) string {
	names := make(map[string]bool)

	for _, holder := range asset.Holders {
		for _, name := range owners[holder] {
			names[name] = true
		}
	}

	if len(names) > 1 {
		return several
	}

	for name := range names {
		return name
	}

	return noProject
}

// owners names the projects behind each object. An object without one belongs to the group that says so.
func (v *View) owners() map[stock.Key][]string {
	owners := make(map[stock.Key][]string)
	add := func(key stock.Key, names ...string) {
		names = slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == "" })
		if len(names) == 0 {
			names = []string{noProject}
		}

		owners[key] = names
	}

	for _, image := range v.Stock.Images {
		add(stock.Key{Kind: stock.KindImage, ID: image.ID}, image.Projects...)
	}

	for _, container := range v.Stock.Containers {
		add(stock.Key{Kind: stock.KindContainer, ID: container.ID}, container.Project)
	}

	for _, volume := range v.Stock.Volumes {
		add(stock.Key{Kind: stock.KindVolume, ID: volume.Name}, volume.Project)
	}

	return owners
}

func (v *View) states() map[string]string {
	states := make(map[string]string)

	for _, names := range v.owners() {
		for _, name := range names {
			if name != noProject {
				states[name] = "down"
			}
		}
	}

	for _, container := range v.Stock.Containers {
		if container.Project != "" && container.Running() {
			states[container.Project] = "running"
		} else if container.Project != "" && states[container.Project] != "running" {
			states[container.Project] = "stopped"
		}
	}

	return states
}

// planned counts the layers of unknown size in a plan.
func planned(wanted *plan.Plan) int {
	total := 0
	for _, item := range wanted.Items {
		total += len(item.Unsized)
	}

	return total
}

func unsized(total int) string {
	if total == 0 {
		return ""
	}

	return " and " + plain.Count(total, "layer") + " of unknown size"
}
