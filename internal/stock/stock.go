// Package stock takes stock of a daemon: what is there, what it takes, and what holds what.
package stock

import (
	"slices"
	"strings"
	"time"

	"github.com/umpty/layerdust/internal/plain"
)

// Kind is a sort of object.
type Kind string

const (
	// KindImage is an image.
	KindImage Kind = "image"
	// KindContainer is a container with its own layer and its log.
	KindContainer Kind = "container"
	// KindVolume is a volume.
	KindVolume Kind = "volume"
	// KindRecord is a piece of build cache.
	KindRecord Kind = "cache"
)

// Key names one object.
type Key struct {
	// Kind is its sort.
	Kind Kind
	// ID is unique within the sort.
	ID string
}

// Part is a sort of space.
type Part string

const (
	// PartImages is what images take.
	PartImages Part = "images"
	// PartContainers is what containers wrote.
	PartContainers Part = "containers"
	// PartLogs is what the logs of containers take.
	PartLogs Part = "logs"
	// PartVolumes is what volumes take.
	PartVolumes Part = "volumes"
	// PartCache is what only the build cache holds.
	PartCache Part = "build cache"
)

// Asset is a piece of disk that comes free when everything that holds it is gone.
type Asset struct {
	// Part is the sort of space.
	Part Part
	// Size is in bytes.
	Size int64
	// Less is how much smaller it can be, because Docker does not tell the size of each piece.
	Less int64
	// More is how much larger it can be.
	More int64
	// Holders keep it.
	Holders []Key
	// Doubt is what may keep it as well. Docker does not tell.
	Doubt []Key
	// Apparent tells that Size is the length of the files, as the daemon gives it. A file with holes takes less, so nothing
	// of it is certain.
	Apparent bool
	// Maybe tells that part of it is counted elsewhere already, so that it is no more than an upper limit.
	Maybe bool
}

// Range is an amount that is known between two limits.
type Range struct {
	// Low is the least.
	Low int64
	// High is the most.
	High int64
}

// Origin is where an image came from.
type Origin string

const (
	// Built is made or loaded on this daemon.
	Built Origin = "built here"
	// Pulled comes from a registry.
	Pulled Origin = "pulled"
	// Unknown is an image of which the daemon does not tell.
	Unknown Origin = "unknown"
)

// Image is an image.
type Image struct {
	// ID names it.
	ID string
	// Names are its tags.
	Names []string
	// Digests are its names with a hash, when they came from a registry or may have.
	Digests []string
	// Leftover is a name that an interrupted removal by this program left.
	Leftover string
	// Created is when it was made, which its maker can set to anything.
	Created time.Time
	// Arrived is when it surely came to this daemon at the latest, or nothing when no time can be trusted.
	Arrived time.Time
	// Services are those of a swarm that ask for it.
	Services []string
	// Tagged is when this daemon last gave it a name.
	Tagged time.Time
	// Origin is where it came from.
	Origin Origin
	// Projects are those that it belongs to.
	Projects []string
	// Parent is the image that the classic builder made it from.
	Parent string
	// Claimed is how many containers the daemon says that use it.
	Claimed int64
	// Size is what docker shows as its size.
	Size int64
	// Unread says why its layers are not known, or nothing.
	Unread string
}

// Title is the name to show for an image.
func (i *Image) Title() string {
	switch {
	case len(i.Names) > 0:
		return i.Names[0]
	case len(i.Digests) > 0:
		return i.Digests[0]
	default:
		return plain.ShortID(i.ID)
	}
}

// Container is a container.
type Container struct {
	// ID names it.
	ID string
	// Name is its name.
	Name string
	// Image is the ID of its image.
	Image string
	// ImageName is the image as it was named at the start.
	ImageName string
	// Project is what it belongs to.
	Project string
	// State is running, exited or another state.
	State string
	// Created is when it was made.
	Created time.Time
	// Started is when it last started.
	Started time.Time
	// Finished is when it last ended.
	Finished time.Time
	// Size is what it wrote in its own layer.
	Size int64
	// Log is its log.
	Log Log
	// Volumes are the names of the volumes it mounts.
	Volumes []string
	// Images are the names or IDs of the images it mounts, as they were given.
	Images []string
	// Apparent tells that Size is the length of the files.
	Apparent bool
}

// Holds tells whether the container mounts an image. Docker does not always protect an image for that.
func (c *Container) Holds(image *Image) bool {
	return slices.ContainsFunc(c.Images, func(given string) bool {
		return Means(given, image.ID, slices.Concat(image.Names, image.Digests))
	})
}

// Means tells whether a name or an ID, as the user of docker gave it, stands for an image with this ID and these names.
func Means(given, id string, names []string) bool {
	given = strings.TrimPrefix(given, "sha256:")
	if given == "" {
		return false
	}

	return strings.HasPrefix(strings.TrimPrefix(id, "sha256:"), given) ||
		slices.ContainsFunc(names, func(name string) bool { return FullName(name) == FullName(given) })
}

// Running tells whether a program runs in it, or will again by itself.
func (c *Container) Running() bool {
	return c.State != "exited" && c.State != "created" && c.State != "dead"
}

// LastUsed is when it last ran, or nothing when it never did.
func (c *Container) LastUsed(now time.Time) time.Time {
	switch {
	case c.Running():
		return now
	case c.Finished.After(c.Started):
		return c.Finished
	default:
		return c.Started
	}
}

// Log is the log of a container.
type Log struct {
	// Driver writes it.
	Driver string
	// Size is what it takes, or what was read of it.
	Size int64
	// Partial tells that the log is larger than Size, because reading stopped.
	Partial bool
	// Limited tells whether the driver throws old lines away.
	Limited bool
	// Unread says why the size is not known, or nothing.
	Unread string
}

// Open tells that the log takes more than its size says.
func (l Log) Open() bool {
	return l.Partial || l.Unread != "" && (l.Driver == jsonFile || l.Driver == localFile)
}

// Volume is a volume.
type Volume struct {
	// Name is its name.
	Name string
	// Project is what it belongs to.
	Project string
	// Driver keeps its data.
	Driver string
	// Elsewhere tells that the data is on another machine or in a directory of the user.
	Elsewhere bool
	// Anonymous tells that docker made up the name.
	Anonymous bool
	// Created is when it was made.
	Created time.Time
	// Size is what it takes, or -1.
	Size int64
	// Containers are the IDs of those that mount it.
	Containers []string
	// Services are those of a swarm that ask for it.
	Services []string
	// Claimed is how many containers the daemon says that use it.
	Claimed int64
}

// Record is a piece of build cache.
type Record struct {
	// ID names it.
	ID string
	// Type is its sort.
	Type string
	// Parents are the records it is made on.
	Parents []string
	// InUse tells whether a build uses it now.
	InUse bool
	// Shared tells whether an image has the same layer.
	Shared bool
	// Unsized tells that it holds a layer of which the daemon does not tell the whole size.
	Unsized bool
	// Size is what the daemon says it takes.
	Size int64
	// Used is when a build last used it.
	Used time.Time
}

// Stock is everything on a daemon.
type Stock struct {
	// Taken is when it was read, on the clock of the daemon.
	Taken time.Time
	// Began is the same moment on the clock of this machine.
	Began time.Time
	// Containerd tells whether the images are in the store of containerd.
	Containerd bool
	// Images are the images.
	Images []*Image
	// Containers are the containers.
	Containers []*Container
	// Volumes are the volumes.
	Volumes []*Volume
	// Records are the build cache.
	Records []*Record
	// Assets are the pieces of disk.
	Assets []*Asset
	// Unmeasured says what is not in the sizes.
	Unmeasured []string
}

// Freed is what comes free on the disk of the daemon when the given objects go together.
func (s *Stock) Freed(gone map[Key]bool) Range {
	var freed Range

	for _, asset := range s.Assets {
		if !all(asset.Holders, gone) {
			continue
		}

		freed.High += asset.Size + asset.More

		if !asset.Maybe && !asset.Apparent && all(asset.Doubt, gone) {
			freed.Low += asset.Size - asset.Less
		}
	}

	return freed
}

func all(keys []Key, gone map[Key]bool) bool {
	for _, key := range keys {
		if !gone[key] {
			return false
		}
	}

	return true
}

// Total is what everything takes together, each piece counted once.
func (s *Stock) Total() int64 {
	total := int64(0)

	for _, asset := range s.Assets {
		if !asset.Maybe {
			total += asset.Size
		}
	}

	return total
}

// UpTo tells whether a sort of space, or everything when none is given, is no more than an upper limit.
func (s *Stock) UpTo(part Part) bool {
	return slices.ContainsFunc(s.Assets, func(asset *Asset) bool {
		return asset.Apparent && asset.Size > 0 && (part == "" || asset.Part == part)
	})
}

// PartSize is what one sort of space takes, each piece counted once.
func (s *Stock) PartSize(part Part) int64 {
	total := int64(0)

	for _, asset := range s.Assets {
		if asset.Part == part && !asset.Maybe {
			total += asset.Size
		}
	}

	return total
}

// enough is how much of a hash has to be given. Docker takes less, but then a name such as db or cafe that is not there
// means whatever starts with it.
const enough = 12

// FindImages returns the images that a name or the start of an ID means.
func (s *Stock) FindImages(reference string) []*Image {
	full := FullName(reference)
	_, digest, pinned := strings.Cut(reference, "@sha256:")
	hash, isHash := strings.CutPrefix(reference, "sha256:")
	hash = strings.ToLower(hash)

	var found []*Image

	for _, image := range s.Images {
		for _, name := range slices.Concat(image.Names, image.Digests) {
			known := FullName(name)
			if !isHash && (known == full || pinned && len(digest) >= enough && strings.HasPrefix(known, full)) {
				return []*Image{image}
			}
		}

		if len(hash) >= enough && strings.HasPrefix(strings.TrimPrefix(image.ID, "sha256:"), hash) {
			found = append(found, image)
		}
	}

	return found
}

// FindContainers returns the containers that a name or the start of an ID means.
func (s *Stock) FindContainers(reference string) []*Container {
	var found []*Container

	for _, container := range s.Containers {
		if container.Name == reference {
			return []*Container{container}
		}

		if len(reference) >= enough && strings.HasPrefix(container.ID, reference) {
			found = append(found, container)
		}
	}

	return found
}

// FindVolume returns the volume with a name.
func (s *Stock) FindVolume(name string) *Volume {
	for _, volume := range s.Volumes {
		if volume.Name == name {
			return volume
		}
	}

	return nil
}

// FindVolumes returns the volumes that a name means. The long names that docker makes up can be cut short.
func (s *Stock) FindVolumes(name string) []*Volume {
	if exact := s.FindVolume(name); exact != nil {
		return []*Volume{exact}
	}

	var found []*Volume

	for _, volume := range s.Volumes {
		if isHash(volume.Name) && len(name) >= enough && strings.HasPrefix(volume.Name, name) {
			found = append(found, volume)
		}
	}

	return found
}

// Users returns the containers that run an image or mount it.
func (s *Stock) Users(image *Image) []*Container {
	var users []*Container

	for _, container := range s.Containers {
		if container.Image == image.ID || container.Holds(image) {
			users = append(users, container)
		}
	}

	return users
}

// FullName completes the name of an image the way docker does.
func FullName(name string) string {
	first, rest, slashes := strings.Cut(name, "/")

	switch {
	case !slashes:
		name = "docker.io/library/" + name
	case first == "docker.io" && !strings.Contains(rest, "/"):
		name = "docker.io/library/" + rest
	case !strings.ContainsAny(first, ".:") && first != "localhost":
		name = "docker.io/" + name
	}

	if strings.Contains(name, "@") || strings.LastIndexByte(name, ':') > strings.LastIndexByte(name, '/') {
		return name
	}

	return name + ":latest"
}
