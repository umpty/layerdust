package stock

import (
	"maps"
	"slices"

	"github.com/umpty/layerdust/internal/plain"
)

// store turns the layers of the images and the build cache into pieces of disk.
func (g *gatherer) store(records []*record) {
	layers := make([]*layer, 0, len(g.layers))
	for _, name := range slices.Sorted(maps.Keys(g.layers)) {
		layers = append(layers, g.layers[name])
	}

	hold(layers, records, g.stock.Images)

	if g.stock.Containerd {
		g.archives(layers)
	}

	contents := make(map[string]*Asset)

	for _, one := range layers {
		g.unpacked(one)

		if one.packed.Size == 0 && one.packed.More == 0 {
			continue
		}

		// The archive of a layer is stored once, whatever is below the layer.
		archive := contents[one.content]
		if archive == nil {
			archive = &Asset{Part: PartImages}
			contents[one.content] = archive
		}

		if one.packed.Size > archive.Size {
			archive.Size, archive.Less, archive.More = one.packed.Size, one.packed.Less, one.packed.More
		}

		archive.Holders = merge(archive.Holders, append(imageKeys(one.images), recordKeys(one.records)...))
		archive.Doubt = merge(archive.Doubt, recordKeys(one.perhaps))
	}

	for _, name := range slices.Sorted(maps.Keys(contents)) {
		g.stock.Assets = append(g.stock.Assets, contents[name])
	}

	g.remains()
	g.cache(records, layers)
}

// unpacked adds the files of a layer. In the store of containerd the build cache keeps a copy of what it built itself.
func (g *gatherer) unpacked(one *layer) {
	files := &Asset{Part: PartImages, Size: one.unpacked, Holders: imageKeys(one.images)}

	for _, entry := range one.records {
		if !g.stock.Containerd || entry.base {
			files.Holders = append(files.Holders, Key{KindRecord, entry.ID})
		}
	}

	for _, entry := range one.perhaps {
		if !g.stock.Containerd || entry.base {
			files.Doubt = append(files.Doubt, Key{KindRecord, entry.ID})
		}
	}

	g.stock.Assets = append(g.stock.Assets, files)
}

// remains adds what an image takes beside the layers that are known.
func (g *gatherer) remains() {
	known := make(map[string]int64)

	for _, one := range g.layers {
		for image := range one.images {
			known[image] += one.unpacked + one.packed.Size
		}
	}

	for _, image := range g.stock.Images {
		const negligible = 100

		rest := &Asset{Part: PartImages, Size: image.Size - known[image.ID], Holders: []Key{{KindImage, image.ID}}}
		if known[image.ID] > 0 && g.foreign[image.ID] == 0 {
			rest.Less = rest.Size
		}

		if rest.Size > image.Size/negligible {
			g.stock.Assets = append(g.stock.Assets, rest)
		}

		if image.Unread != "" {
			g.skipf("what the image %s shares with others, because %s", plain.Text(image.Title()), image.Unread)
		}
	}
}

func (g *gatherer) cache(records []*record, layers []*layer) {
	copies := make(map[*record]int64)

	for _, one := range layers {
		for _, entry := range one.records {
			copies[entry] = one.unpacked
		}
	}

	for _, entry := range records {
		g.stock.Records = append(g.stock.Records, &entry.Record)
		asset := &Asset{Part: PartCache, Size: entry.Size, Holders: []Key{{KindRecord, entry.ID}}}
		size, matched := copies[entry]

		switch {
		case !entry.Shared:
		case !g.stock.Containerd || entry.base:
			continue
		case matched:
			asset.Size = size
		default:
			asset.Size = entry.Size / 2 //nolint:mnd // the files and their archive, which an image has too
		}

		g.stock.Assets = append(g.stock.Assets, asset)
	}
}

func recordKeys(records []*record) []Key {
	keys := make([]Key, 0, len(records))
	for _, entry := range records {
		keys = append(keys, Key{KindRecord, entry.ID})
	}

	return keys
}

func merge(first, second []Key) []Key {
	for _, key := range second {
		if !slices.Contains(first, key) {
			first = append(first, key)
		}
	}

	return first
}
