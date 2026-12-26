package stock

import (
	"slices"
	"strings"

	"github.com/umpty/layerdust/internal/engine"
)

// regular is the type of a record that holds a layer.
const regular = "regular"

// slack is how much larger than its files the archive of a small layer can be.
const slack = 64 << 10

// record is a piece of build cache with what is needed to find the layers that it holds.
type record struct {
	Record

	// base tells that the layer was pulled, and not made by a build.
	base bool
	// apart tells that the daemon keeps files and archives apart.
	apart    bool
	about    string
	children []*record
	depth    int
}

// newRecords reads the build cache. The daemon does not say which layer of which image a record holds, only that there
// is one, so it is found by walking both trees from the bottom and comparing sizes.
func newRecords(usage []engine.CacheRecord, containerd bool) []*record {
	records := make([]*record, 0, len(usage))
	byID := make(map[string]*record, len(usage))

	for index := range usage {
		entry := newRecord(&usage[index])
		entry.apart = containerd
		entry.Unsized = entry.base && !entry.Shared && (containerd || entry.Size == 0)
		records = append(records, entry)
		byID[entry.ID] = entry
	}

	for _, entry := range records {
		for _, parent := range entry.Parents {
			if below := byID[parent]; below != nil {
				below.children = append(below.children, entry)
			}
		}
	}

	for _, entry := range records {
		entry.depth = depth(entry, byID)
	}

	return records
}

func newRecord(given *engine.CacheRecord) *record {
	about := given.Description
	base := given.Type == regular &&
		(about == "" || strings.HasPrefix(about, "pulled from ") || strings.HasPrefix(about, "from local"))
	entry := &record{base: base, about: about}
	entry.ID, entry.Type, entry.Parents = given.ID, given.Type, given.Below()
	entry.InUse, entry.Shared, entry.Size, entry.Used = given.InUse, given.Shared, max(given.Size, 0), given.CreatedAt

	if given.LastUsedAt != nil {
		entry.Used = *given.LastUsedAt
	}

	return entry
}

func depth(entry *record, byID map[string]*record) int {
	steps := 0

	for len(entry.Parents) > 0 && steps <= len(byID) {
		below := byID[entry.Parents[0]]
		if below == nil {
			break
		}

		entry = below
		steps++
	}

	return steps
}

// layer is one layer of one or more images.
type layer struct {
	content  string
	step     string
	index    int
	below    *layer
	unpacked int64
	packed   archive
	images   map[string]bool
	records  []*record
	perhaps  []*record
}

type layerSet map[*layer]bool

// hold notes on each layer which records keep it. A record starts with every layer at its height that it can be, and
// then its neighbors rule out the most.
func hold(layers []*layer, records []*record, images []*Image) {
	candidates := make(map[*record]layerSet)

	for _, entry := range records {
		if entry.Type == regular && entry.Shared {
			candidates[entry] = entry.candidates(layers, images)
		}
	}

	compare(candidates)

	for _, entry := range records {
		if found, shared := candidates[entry]; shared {
			entry.note(layers, found)
		}
	}
}

func (r *record) note(layers []*layer, found layerSet) {
	for _, one := range layers {
		switch {
		case found[one] && len(found) == 1:
			one.records = append(one.records, r)
		case found[one], len(found) == 0 && r.fits(one):
			one.perhaps = append(one.perhaps, r)
		}
	}
}

// compare looks at each two records on top of each other, until nothing changes.
func compare(candidates map[*record]layerSet) {
	for changed := true; changed; {
		changed = false

		for entry, found := range candidates {
			for _, above := range entry.children {
				if upper := candidates[above]; len(upper) > 0 && len(above.Parents) == 1 && len(found) > 0 {
					changed = narrow(found, upper) || changed
				}
			}
		}
	}
}

// narrow keeps the layers of two records, one on top of the other, that are on top of each other too.
func narrow(lower, upper layerSet) bool {
	changed := false
	reached := make(layerSet, len(upper))

	for one := range upper {
		if one.below == nil || !lower[one.below] {
			delete(upper, one)

			changed = true

			continue
		}

		reached[one.below] = true
	}

	for one := range lower {
		if !reached[one] {
			delete(lower, one)

			changed = true
		}
	}

	return changed
}

func (r *record) candidates(layers []*layer, images []*Image) layerSet {
	found := make(layerSet)

	if len(r.Parents) > 1 {
		return found
	}

	from := r.from(images)

	for _, one := range layers {
		if one.index == r.depth && r.fits(one) && r.made(one) && (from == "" || one.images[from]) {
			found[one] = true
		}
	}

	return found
}

// from finds the image that a record says it was pulled as, or nothing.
func (r *record) from(images []*Image) string {
	_, digest, pinned := strings.Cut(r.about, "@sha256:")
	if !r.base || !pinned {
		return ""
	}

	for _, image := range images {
		if slices.ContainsFunc(image.Digests, func(known string) bool { return strings.HasSuffix(known, "@sha256:"+digest) }) {
			return image.ID
		}
	}

	return ""
}

// fits compares the sizes.
func (r *record) fits(one *layer) bool {
	if !r.apart {
		return r.Size == one.unpacked || r.base && r.Size == 0
	}

	if r.Size > 2*one.unpacked+one.unpacked/100+slack {
		return false
	}

	return r.base || r.Size >= one.unpacked
}

// made compares the instruction of the record with that of the layer. Both are written down in another way.
func (r *record) made(one *layer) bool {
	step := strings.TrimSuffix(strings.Join(strings.Fields(one.step), " "), " # buildkit")

	if _, command, runs := strings.Cut(r.about, "mount / from exec "); runs {
		return strings.HasPrefix(step, "RUN ") && strings.HasSuffix(step, strings.Join(strings.Fields(command), " "))
	}

	if place, instruction, builds := strings.Cut(r.about, "] "); builds && strings.HasPrefix(place, "[") {
		words, others := strings.Fields(instruction), strings.Fields(step)

		return len(words) > 0 && len(others) > 0 && words[0] == others[0] && words[len(words)-1] == others[len(others)-1]
	}

	return true
}
