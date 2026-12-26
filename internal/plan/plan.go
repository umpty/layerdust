// Package plan decides what a run removes, and removes exactly that.
package plan

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/umpty/layerdust/internal/plain"
	"github.com/umpty/layerdust/internal/stock"
	"github.com/umpty/layerdust/internal/verdict"
)

var (
	errUnknown   = errors.New("there is no")
	errAmbiguous = errors.New("more than one")
	errStays     = errors.New("cannot go")
)

// Selection is what the user named.
type Selection struct {
	// Images are names or IDs.
	Images []string
	// Containers are names or IDs.
	Containers []string
	// Volumes are names.
	Volumes []string
	// Pullable are the IDs of images that a registry still has.
	Pullable []string
	// Cache is the build cache that is not needed.
	Cache bool
}

// Empty tells whether nothing was named.
func (s *Selection) Empty() bool {
	return !s.Cache && len(s.Images)+len(s.Containers)+len(s.Volumes)+len(s.Pullable) == 0
}

// Item is one thing that goes.
type Item struct {
	// Key names the object. All build cache is one item without an ID.
	Key stock.Key
	// Title is what to show for it.
	Title string
	// Reason says why it can go.
	Reason string
	// Names are the names of an image, which go with it.
	Names []string
	// Digests are the names with a hash of an image.
	Digests []string
	// OnlyName is the one name that goes while the image stays under another, or nothing.
	OnlyName string
	// Records are the pieces of build cache.
	Records []string
	// Unsized are the pieces of build cache of which the size is not known.
	Unsized []string
	// Pullable tells that it goes because a registry has it.
	Pullable bool
}

// Plan is what a run removes, in the order in which it does.
type Plan struct {
	// Items are what goes.
	Items []*Item
	// Freed is what comes free.
	Freed stock.Range
	// Cutoff is the moment since when the build cache was not used.
	Cutoff time.Time
	// Options are what the user has to give docker, and this program, to reach the same daemon.
	Options string

	stock *stock.Stock
}

// Make plans the removal of what was named, or of what is certainly not needed when nothing was named.
func Make(
	taken *stock.Stock, found map[stock.Key]verdict.Judgement, rules verdict.Rules, selection *Selection,
) (*Plan, error) {
	maker := &maker{
		plan: &Plan{stock: taken, Cutoff: rules.Cutoff(taken.Taken)}, stock: taken, found: found, rules: rules,
		gone: make(map[stock.Key]bool),
	}

	if selection.Empty() {
		maker.unneeded()
	} else if err := maker.named(selection); err != nil {
		return nil, err
	}

	maker.plan.Freed = taken.Freed(maker.gone)

	return maker.plan, nil
}

type maker struct {
	plan  *Plan
	rules verdict.Rules
	stock *stock.Stock
	found map[stock.Key]verdict.Judgement
	gone  map[stock.Key]bool
}

func (m *maker) unneeded() {
	for _, image := range m.stock.Images {
		if m.found[stock.Key{Kind: stock.KindImage, ID: image.ID}].Verdict == verdict.Unneeded {
			m.image(image)
		}
	}

	m.order()
	m.cache()
}

func (m *maker) cache() {
	found := verdict.Cache(m.stock, m.rules, m.gone)
	cache := &Item{Key: stock.Key{Kind: stock.KindRecord}, Title: "build cache"}

	for _, record := range m.stock.Records {
		key := stock.Key{Kind: stock.KindRecord, ID: record.ID}
		if found[key].Verdict != verdict.Unneeded {
			continue
		}

		cache.Records = append(cache.Records, record.ID)
		cache.Reason = found[key].Reason
		m.gone[key] = true

		if record.Unsized {
			cache.Unsized = append(cache.Unsized, record.ID)
		}
	}

	if len(cache.Records) > 0 {
		m.plan.Items = append(m.plan.Items, cache)
	}
}

func (m *maker) named(selection *Selection) error {
	if err := each(selection.Containers, m.namedContainer); err != nil {
		return err
	}

	if err := m.namedImages(selection.Images); err != nil {
		return err
	}

	for _, id := range selection.Pullable {
		for _, image := range m.stock.FindImages(id) {
			if !m.gone[stock.Key{Kind: stock.KindImage, ID: image.ID}] {
				m.image(image).Pullable = true
			}
		}
	}

	m.order()

	if err := each(selection.Volumes, m.namedVolume); err != nil {
		return err
	}

	if selection.Cache {
		m.cache()
	}

	return nil
}

func each(names []string, add func(string) error) error {
	for _, name := range names {
		if err := add(name); err != nil {
			return err
		}
	}

	return nil
}

func (m *maker) namedContainer(name string) error {
	found := m.stock.FindContainers(name)
	if err := single("container", name, len(found)); err != nil {
		return err
	}

	key := stock.Key{Kind: stock.KindContainer, ID: found[0].ID}
	if m.found[key].Verdict == verdict.InUse {
		return fmt.Errorf("the container %s %w: it is %s", plain.Text(found[0].Name), errStays, m.found[key].Reason)
	}

	if !m.gone[key] {
		m.gone[key] = true
		m.plan.Items = append(m.plan.Items, &Item{
			Key: key, Title: found[0].Name, Reason: strings.TrimSuffix(m.found[key].Reason, ", can be started again") + ", what it wrote is lost for good",
		})
	}

	return nil
}

// namedImages plans the removal of images by their names. An image goes when all its names are given, or its ID.
func (m *maker) namedImages(names []string) error {
	given := make(map[*stock.Image][]string)

	var images []*stock.Image

	for _, name := range names {
		found := m.stock.FindImages(name)
		if err := single("image", name, len(found)); err != nil {
			return err
		}

		image := found[0]
		if !slices.Contains(images, image) {
			images = append(images, image)
		}

		if known := givenName(image, name); known == "" {
			given[image] = image.Names
		} else if !slices.Contains(given[image], known) {
			given[image] = append(slices.Clone(given[image]), known)
		}
	}

	for _, image := range images {
		if err := m.namedImage(image, given[image]); err != nil {
			return err
		}
	}

	return nil
}

func (m *maker) namedImage(image *stock.Image, given []string) error {
	key := stock.Key{Kind: stock.KindImage, ID: image.ID}

	for _, name := range image.Names {
		if slices.Contains(given, name) {
			continue
		}

		for _, taken := range given {
			m.plan.Items = append(m.plan.Items, &Item{
				Key: key, Title: taken, OnlyName: taken, Reason: "only the name goes, the image stays as " + plain.Short(name),
			})
		}

		return nil
	}

	users := m.stock.Users(image)
	needed := len(users) == 0 && m.found[key].Verdict == verdict.InUse

	for _, user := range users {
		needed = needed || !m.gone[stock.Key{Kind: stock.KindContainer, ID: user.ID}]
	}

	if needed {
		return fmt.Errorf("the image %s %w: %s", plain.Text(image.Title()), errStays, m.found[key].Reason)
	}

	m.image(image)

	return nil
}

func givenName(image *stock.Image, name string) string {
	for _, known := range image.Names {
		if stock.FullName(known) == stock.FullName(name) {
			return known
		}
	}

	return ""
}

func (m *maker) namedVolume(name string) error {
	found := m.stock.FindVolumes(name)
	if err := single("volume", name, len(found)); err != nil {
		return err
	}

	volume := found[0]
	key := stock.Key{Kind: stock.KindVolume, ID: volume.Name}

	for _, user := range volume.Containers {
		if !m.gone[stock.Key{Kind: stock.KindContainer, ID: user}] {
			return fmt.Errorf("the volume %s %w: it is %s", plain.Text(name), errStays, m.found[key].Reason)
		}
	}

	if len(volume.Containers) == 0 && m.found[key].Verdict == verdict.InUse {
		return fmt.Errorf("the volume %s %w: it is %s", plain.Text(name), errStays, m.found[key].Reason)
	}

	if !m.gone[key] {
		m.gone[key] = true
		m.plan.Items = append(m.plan.Items, &Item{Key: key, Title: volume.Name, Reason: "its data is lost for good"})
	}

	return nil
}

func single(kind, name string, count int) error {
	switch count {
	case 0:
		return fmt.Errorf("%w %s %s", errUnknown, kind, plain.Text(name))
	case 1:
		return nil
	default:
		return fmt.Errorf("%w %s starts with %s", errAmbiguous, kind, plain.Text(name))
	}
}

// image adds an image, and the steps below it that the classic builder left and nothing else needs.
func (m *maker) image(image *stock.Image) *Item {
	key := stock.Key{Kind: stock.KindImage, ID: image.ID}
	item := &Item{
		Key: key, Title: image.Title(), Reason: m.found[key].Reason, Names: image.Names, Digests: image.Digests,
	}
	m.gone[key] = true
	m.plan.Items = append(m.plan.Items, item)

	for _, parent := range m.stock.Images {
		below := stock.Key{Kind: stock.KindImage, ID: parent.ID}

		if parent.ID != image.Parent || m.gone[below] || len(parent.Names)+len(parent.Digests) > 0 || parent.Claimed > 0 ||
			len(m.stock.Users(parent)) > 0 {
			continue
		}

		if slices.ContainsFunc(m.stock.Images, func(other *stock.Image) bool {
			return other.Parent == parent.ID && !m.gone[stock.Key{Kind: stock.KindImage, ID: other.ID}]
		}) {
			continue
		}

		m.image(parent).Reason = "a step of " + plain.Short(image.Title())
	}

	return item
}

// order puts each image before the one it was made from, because the daemon refuses the other way.
func (m *maker) order() {
	parents := make(map[string]string, len(m.stock.Images))
	for _, image := range m.stock.Images {
		parents[image.ID] = image.Parent
	}

	height := func(item *Item) int {
		if item.Key.Kind != stock.KindImage {
			return len(parents) + 1
		}

		steps := 0
		for id := parents[item.Key.ID]; id != "" && steps < len(parents); id = parents[id] {
			steps++
		}

		return steps
	}

	slices.SortStableFunc(m.plan.Items, func(first, second *Item) int { return height(second) - height(first) })
}

// Alone is what comes free when only the named item goes.
func (p *Plan) Alone(item *Item) stock.Range {
	return p.stock.Freed(item.keys())
}

func (i *Item) keys() map[stock.Key]bool {
	keys := make(map[stock.Key]bool, len(i.Records)+1)

	if i.Key.Kind != stock.KindRecord {
		if i.OnlyName == "" {
			keys[i.Key] = true
		}

		return keys
	}

	for _, id := range i.Records {
		keys[stock.Key{Kind: stock.KindRecord, ID: id}] = true
	}

	return keys
}

// docker is how docker is called for the same daemon.
func (p *Plan) docker() string { return "docker" + p.Options }

// Leftover is the name that an image carries for the moment of its removal.
func Leftover(id string) string {
	return stock.LeftoverRepository + ":" + leftoverTag(id)
}

func leftoverTag(id string) string {
	return strings.ToLower(plain.ShortID(id))
}
