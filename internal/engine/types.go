package engine

import "time"

// Version is what the daemon says about its versions.
type Version struct {
	// Version is that of the daemon.
	Version string
	// APIVersion is the newest version of the interface.
	APIVersion string `json:"ApiVersion"`
	// MinAPIVersion is the oldest one it still answers to.
	MinAPIVersion string
	// Os is the system of its containers.
	Os string
	// Components are the programs it is made of.
	Components []Component
}

// Component is a program behind the daemon.
type Component struct {
	// Name is that of the program.
	Name string
}

// Info is what the daemon says about itself.
type Info struct {
	// ServerVersion is the version of the daemon.
	ServerVersion string
	// Driver stores the layers.
	Driver string
	// DriverStatus holds facts about the driver as pairs.
	DriverStatus [][2]string
	// OperatingSystem is where the daemon runs.
	OperatingSystem string
	// SystemTime is the time on its clock.
	SystemTime time.Time
	// Swarm is its place in a swarm.
	Swarm Swarm
}

// Swarm is the place of a daemon in a swarm.
type Swarm struct {
	// LocalNodeState is active when it is in one.
	LocalNodeState string
	// ControlAvailable tells whether it is a manager.
	ControlAvailable bool
}

// Service is a service of a swarm.
type Service struct {
	// Spec is what it is made to be.
	Spec ServiceSpec
}

// ServiceSpec is what a service is made to be.
type ServiceSpec struct {
	// Name is its name.
	Name string
	// TaskTemplate describes its containers.
	TaskTemplate TaskTemplate
}

// TaskTemplate describes the containers of a service.
type TaskTemplate struct {
	// ContainerSpec is one container.
	ContainerSpec ContainerSpec
}

// ContainerSpec is one container of a service.
type ContainerSpec struct {
	// Image is the image, with its hash.
	Image string
	// Mounts are the volumes and directories.
	Mounts []ServiceMount
}

// ServiceMount is something mounted in the containers of a service.
type ServiceMount struct {
	// Type is volume, bind, image or another kind.
	Type string
	// Source is the name of the volume or image.
	Source string
}

// Event is something that happened to an image.
type Event struct {
	// Action is create, load, tag or another word.
	Action string `json:"Action"`
	// Actor is the image.
	Actor Actor `json:"Actor"`
	// TimeNano is when, in nanoseconds.
	TimeNano int64 `json:"timeNano"`
}

// Actor is what an event is about.
type Actor struct {
	// ID names it.
	ID string `json:"ID"`
}

// Containerd tells whether the images are in the store of containerd.
func (i *Info) Containerd() bool {
	for _, pair := range i.DriverStatus {
		if pair[0] == "driver-type" && pair[1] == "io.containerd.snapshotter.v1" {
			return true
		}
	}

	return false
}

// Usage is everything that takes space.
type Usage struct {
	// Images are the images with their sizes.
	Images []ImageSummary
	// Containers are the containers with their sizes.
	Containers []ContainerSummary
	// Volumes are the volumes with their sizes.
	Volumes []Volume
	// Cache is the build cache.
	Cache []CacheRecord
}

type usageItems[T any] struct{ Items []T }

type usageAnswer struct {
	Images          []ImageSummary
	Containers      []ContainerSummary
	Volumes         []Volume
	BuildCache      []CacheRecord
	ImageUsage      usageItems[ImageSummary]
	ContainerUsage  usageItems[ContainerSummary]
	VolumeUsage     usageItems[Volume]
	BuildCacheUsage usageItems[CacheRecord]
}

// usage reads the fields that are filled: older daemons use the plain lists, newer ones the lists with totals.
func (a *usageAnswer) usage() Usage {
	return Usage{
		Images:     either(a.Images, a.ImageUsage.Items),
		Containers: either(a.Containers, a.ContainerUsage.Items),
		Volumes:    either(a.Volumes, a.VolumeUsage.Items),
		Cache:      either(a.BuildCache, a.BuildCacheUsage.Items),
	}
}

func either[T any](first, second []T) []T {
	if len(first) > 0 {
		return first
	}

	return second
}

// Platform is a system that an image is made for.
type Platform struct {
	// Architecture is the processor.
	Architecture string `json:"architecture"`
	// OS is the system.
	OS string `json:"os"`
	// Variant is the version of the processor.
	Variant string `json:"variant,omitempty"`
}

// Descriptor names content.
type Descriptor struct {
	// Digest is the hash of the content.
	Digest string `json:"digest"`
	// Platform is what the content is made for.
	Platform *Platform `json:"platform"`
}

// Manifest is one variant of an image.
type Manifest struct {
	// Descriptor names the variant.
	Descriptor Descriptor
	// Available tells whether its content is here.
	Available bool
	// Kind is image or attestation.
	Kind string
}

// ImageSummary is an image in a list.
type ImageSummary struct {
	// ID names the image.
	ID string `json:"Id"`
	// ParentID is the image it was made from, for the classic builder.
	ParentID string `json:"ParentId"`
	// RepoTags are its names.
	RepoTags []string
	// RepoDigests are its names with a hash.
	RepoDigests []string
	// Created is when it was made, in seconds.
	Created int64
	// Size is what it takes in total.
	Size int64
	// SharedSize is the part it shares with other images, or -1.
	SharedSize int64
	// Containers is how many use it, or -1.
	Containers int64
	// Labels were set when it was made.
	Labels map[string]string
	// Manifests are its variants, from newer daemons with the store of containerd.
	Manifests []Manifest
}

// Image is the description of one image.
type Image struct {
	// ID names the image.
	ID string `json:"Id"`
	// RepoTags are its names.
	RepoTags []string
	// RepoDigests are its names with a hash.
	RepoDigests []string
	// Created is when it was made, which its maker can set to anything.
	Created string
	// RootFS lists the layers, the lowest first.
	RootFS RootFS
	// Metadata is what this daemon noted.
	Metadata Metadata
	// Identity says where it came from, from newer daemons.
	Identity Identity
}

// RootFS is what the files of an image are made of.
type RootFS struct {
	// Layers are the hashes of the layers.
	Layers []string
}

// Metadata is what a daemon noted about an image.
type Metadata struct {
	// LastTagTime is when the image last got a name.
	LastTagTime time.Time
}

// Identity is where an image came from.
type Identity struct {
	// Build has an entry for each build that made it.
	Build []BuildOrigin
	// Pull has an entry for each registry that it came from.
	Pull []any
}

// BuildOrigin is a build that made an image.
type BuildOrigin struct {
	// CreatedAt is when the image was made here, on the clock of the daemon.
	CreatedAt time.Time
}

// Step is one step of the history of an image.
type Step struct {
	// CreatedBy is the instruction.
	CreatedBy string
	// Size is what the step added.
	Size int64
	// Created is when it was made, in seconds.
	Created int64
}

// Mount is something mounted in a container.
type Mount struct {
	// Type is volume, bind or another kind.
	Type string
	// Name is that of the volume, or the name or ID of the image as it was given.
	Name string
	// Destination is where the container sees it.
	Destination string
}

// ContainerSummary is a container in a list.
type ContainerSummary struct {
	// ID names the container.
	ID string `json:"Id"`
	// Names are its names, each behind a slash.
	Names []string
	// Image is the image as it was named at the start.
	Image string
	// ImageID is the image it runs.
	ImageID string
	// Labels were set when it was made.
	Labels map[string]string
	// State is running, exited or another state.
	State string
	// Created is when it was made, in seconds.
	Created int64
	// SizeRw is what it wrote in its own layer.
	SizeRw int64
	// SizeRootFs is that and the layers of its image.
	SizeRootFs int64
	// Mounts are the volumes and directories it uses.
	Mounts []Mount
}

// State is the state of a container.
type State struct {
	// Status is running, exited or another state.
	Status string
	// StartedAt is when it last started.
	StartedAt time.Time
	// FinishedAt is when it last ended.
	FinishedAt time.Time
}

// Container is the description of one container.
type Container struct {
	// State is what it does now.
	State State
	// LogPath is the file of its log on the machine of the daemon.
	LogPath string
	// Config is how it was made.
	Config Config
	// HostConfig is how it runs.
	HostConfig HostConfig
}

// Config is how a container was made.
type Config struct {
	// Tty tells whether it writes to a terminal.
	Tty bool
}

// HostConfig is how a container runs.
type HostConfig struct {
	// LogConfig is how it keeps its log.
	LogConfig LogConfig
}

// LogConfig is how a log is kept.
type LogConfig struct {
	// Type is the driver.
	Type string
	// Config are the settings of the driver.
	Config map[string]string
}

// Volume is a volume.
type Volume struct {
	// Name is that of the volume.
	Name string
	// Driver keeps the data.
	Driver string
	// CreatedAt is when it was made.
	CreatedAt string
	// Labels were set when it was made.
	Labels map[string]string
	// Options are those of the driver. They can hold a password.
	Options map[string]string
	// UsageData is what it takes.
	UsageData *VolumeUsage
}

// VolumeUsage is what a volume takes.
type VolumeUsage struct {
	// Size is in bytes, or -1.
	Size int64
	// RefCount is how many containers use it, or -1.
	RefCount int64
}

// CacheRecord is one piece of build cache.
type CacheRecord struct {
	// ID names the record.
	ID string
	// Parent is the record below it, from older daemons.
	Parent string
	// Parents are the records below it.
	Parents []string
	// SpacedParents are the same, under the name with a space that many daemons send.
	SpacedParents []string `json:" Parents"`
	// Type is regular, a source, a cache mount or another kind.
	Type string
	// Description is the instruction behind it. It can hold a password.
	Description string
	// InUse tells whether a build uses it now.
	InUse bool
	// Shared tells whether an image has the same layer.
	Shared bool
	// Size is what it takes.
	Size int64
	// CreatedAt is when it was made.
	CreatedAt time.Time
	// LastUsedAt is when a build last used it.
	LastUsedAt *time.Time
}

// Below lists the records that this one is made on.
func (r *CacheRecord) Below() []string {
	switch {
	case len(r.Parents) > 0:
		return r.Parents
	case len(r.SpacedParents) > 0:
		return r.SpacedParents
	case r.Parent != "":
		return []string{r.Parent}
	default:
		return nil
	}
}

// Pruned is what a removal of build cache did.
type Pruned struct {
	// CachesDeleted are the records that are gone.
	CachesDeleted []string
	// SpaceReclaimed is what the daemon says that came free.
	SpaceReclaimed uint64
}
