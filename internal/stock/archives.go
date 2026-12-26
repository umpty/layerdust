package stock

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

// archive is the size of the packed form of a layer, which the store of containerd keeps beside the files.
type archive struct {
	Size int64
	Less int64
	More int64

	known bool
}

// archives finds the size of the archive of each layer. Docker gives the sum of all archives of an image and of the
// shared ones among them. The build cache gives single ones. What is left between those is divided by the size of the
// files, with the limits between which it can be.
func (g *gatherer) archives(layers []*layer) {
	for _, one := range layers {
		for _, entry := range one.records {
			if size := archiveOf(entry, one); size >= 0 {
				one.packed = archive{Size: size, known: true}
			}
		}
	}

	sizes := make(map[string]int64, len(g.stock.Images))
	for _, image := range g.stock.Images {
		sizes[image.ID] = image.Size
	}

	members := make(map[string][]*layer)

	for _, one := range layers {
		for image := range one.images {
			members[image] = append(members[image], one)
		}
	}

	// An image with few layers says the most about each, and others are made on top of it.
	order := slices.SortedFunc(maps.Keys(members), func(first, second string) int {
		return cmp.Or(cmp.Compare(len(members[first]), len(members[second])), cmp.Compare(first, second))
	})

	for _, image := range order {
		divide(members[image], sizes[image], g.shared[image])
	}
}

// archiveOf reads the size of an archive from build cache, or returns -1. A record of a pulled layer counts the files
// only when the daemon unpacked them for the build.
func archiveOf(entry *record, one *layer) int64 {
	const negligible = 50

	if size := entry.Size - one.unpacked; !entry.base || size > one.unpacked/negligible {
		return size
	}

	return entry.Size
}

func divide(layers []*layer, size, shared int64) {
	var own, common []*layer

	files, commonFiles := int64(0), int64(0)

	for _, one := range layers {
		files += one.unpacked

		if len(one.images) > 1 {
			common = append(common, one)
			commonFiles += one.unpacked
		} else {
			own = append(own, one)
		}
	}

	archives := max(size-files, 0)
	commonArchives := shared - commonFiles

	// Some daemons leave the archives out of the shared size.
	if commonArchives < commonFiles/100 || commonArchives > archives {
		spread(layers, archives)

		return
	}

	spread(own, archives-commonArchives)
	spread(common, commonArchives)
}

// spread divides a sum over the layers whose archive is not known yet. Layers of the same images come and go together, so
// only the division between such groups is uncertain.
func spread(layers []*layer, sum int64) {
	groups := make(map[string][]*layer)
	files := make(map[string]int64)
	open := int64(0)

	for _, one := range layers {
		if one.packed.known {
			sum -= one.packed.Size

			continue
		}

		key := strings.Join(slices.Sorted(maps.Keys(one.images)), " ")
		groups[key] = append(groups[key], one)
		files[key] += one.unpacked
		open += one.unpacked
	}

	sum = max(sum, 0)

	most := make(map[string]int64, len(groups))
	allMost := int64(0)

	for key := range groups {
		most[key] = min(sum, files[key]+files[key]/100+slack)
		allMost += most[key]
	}

	for key, group := range groups {
		if len(groups) == 1 {
			most[key] = sum
			allMost = sum
		}

		likely := portion(sum, files[key], open)
		highest := max(most[key], likely)
		lowest := min(max(sum-(allMost-most[key]), 0), likely)

		for _, one := range group {
			one.packed = archive{
				Size: portion(likely, one.unpacked, files[key]), Less: portion(likely-lowest, one.unpacked, files[key]),
				More: portion(highest-likely, one.unpacked, files[key]), known: true,
			}
		}
	}
}

func portion(whole, part, total int64) int64 {
	if total <= 0 {
		return 0
	}

	return int64(float64(whole) * (float64(part) / float64(total)))
}
