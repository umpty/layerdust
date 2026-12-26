// Package fake is a daemon for tests: it keeps invented images, containers, volumes and build cache in memory, and
// answers and refuses the way a real one does. What it does was compared with real daemons.
package fake

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umpty/layerdust/internal/engine"
)

const (
	labels  = "Labels"
	bytes   = "Size"
	force   = "force"
	images  = "images"
	kindKey = "Type"
	nameKey = "Name"
	created = "Created"
)

// Layer is one layer of an image.
type Layer struct {
	// Hash names it.
	Hash string
	// Files is the size of its files.
	Files int64
	// Archive is the size of its archive.
	Archive int64
	// Step is the instruction that made it.
	Step string
}

// Image is an image.
type Image struct {
	// ID names it.
	ID string
	// Names are its tags.
	Names []string
	// Digests are its names with a hash.
	Digests []string
	// Layers are its layers, the lowest first.
	Layers []Layer
	// Settings are instructions that made no layer. They come last.
	Settings []string
	// Parent is the image it was made from by the classic builder.
	Parent string
	// Created is when it was made.
	Created time.Time
	// Below is when its lowest step was made, when that is not the same.
	Below time.Time
	// Tagged is when it last got a name.
	Tagged time.Time
	// Labels were set when it was made.
	Labels map[string]string
	// Foreign is the size of archives for other platforms, which some daemons add without telling.
	Foreign int64
	// Built tells that it was made here, for daemons that know.
	Built bool
	// BuiltAt is when, for daemons that know.
	BuiltAt time.Time
	// Pulled tells that it came from a registry, for daemons that know.
	Pulled bool
}

// Container is a container.
type Container struct {
	// ID names it.
	ID string
	// Name is its name.
	Name string
	// Image is the ID of its image.
	Image string
	// State is running, exited or another state.
	State string
	// Labels were set when it was made.
	Labels map[string]string
	// Started is when it last started.
	Started time.Time
	// Finished is when it last ended.
	Finished time.Time
	// Written is the size of its own layer.
	Written int64
	// Log are the lines of its log.
	Log []string
	// Driver is that of its log.
	Driver string
	// Volumes are the names of the volumes it mounts.
	Volumes []string
	// Images are the names or IDs of the images it mounts.
	Images []string
}

// Service is a service of a swarm that runs nowhere.
type Service struct {
	// Name is its name.
	Name string
	// Image is what it asks for.
	Image string
	// Volume is a volume it asks for.
	Volume string
}

// Event is something that happened to an image.
type Event struct {
	// Action is create, load or another word.
	Action string
	// ID names the image.
	ID string
	// When is when.
	When time.Time
}

// Volume is a volume.
type Volume struct {
	// Name is its name.
	Name string
	// Size is what it takes.
	Size int64
	// Driver keeps it.
	Driver string
	// Created is when it was made.
	Created time.Time
	// Labels were set when it was made.
	Labels map[string]string
	// Options are those of the driver.
	Options map[string]string
}

// Record is a piece of build cache.
type Record struct {
	// ID names it.
	ID string `json:"ID"`
	// Parents are what it is made on. Real daemons send them under a name with a space.
	Parents []string `json:" Parents,omitempty"`
	// Type is its sort.
	Type string `json:"Type"`
	// Description is the instruction behind it.
	Description string `json:"Description"`
	// InUse tells that a build uses it.
	InUse bool `json:"InUse"`
	// Shared tells that an image has it too.
	Shared bool `json:"Shared"`
	// Size is what it takes.
	Size int64 `json:"Size"`
	// CreatedAt is when it was made.
	CreatedAt time.Time `json:"CreatedAt"`
	// LastUsedAt is when it was last used.
	LastUsedAt *time.Time `json:"LastUsedAt"`
}

// Daemon is a daemon in memory.
type Daemon struct {
	// Containerd makes it a daemon with the store of containerd.
	Containerd bool
	// Version is what it answers to /version.
	Version map[string]any
	// Images are its images.
	Images []*Image
	// Containers are its containers.
	Containers []*Container
	// Volumes are its volumes.
	Volumes []*Volume
	// Records are its build cache.
	Records []*Record
	// Services are those of its swarm.
	Services []*Service
	// Worker makes it a member of a swarm that is no manager.
	Worker bool
	// Events are what it remembers.
	Events []*Event
	// Registry says which hash each reference has in the registry.
	Registry map[string]string
	// Plugins is the number of its plugins.
	Plugins int
	// Claims is how many containers the daemon says that use an image or a volume, without listing them.
	Claims map[string]int
	// Deaf lets the daemon say yes to a removal and do nothing.
	Deaf bool
	// Busy lets the registry refuse to answer.
	Busy bool
	// Says is how it refuses.
	Says string
	// Broken is a path at which the daemon fails.
	Broken string
	// Heals is after how many failures it goes on, or 0 for never.
	Heals int

	lock     sync.Mutex
	before   func(method, path string)
	after    func(method, path string)
	requests []string
}

// New returns an empty daemon.
func New() *Daemon {
	return &Daemon{Version: map[string]any{
		"Version": "29.0.0", "ApiVersion": "1.52", "MinAPIVersion": "1.40", "Os": "linux",
	}}
}

// Start lets the daemon listen, and returns its address.
func (d *Daemon) Start(t *testing.T) string {
	t.Helper()

	server := httptest.NewServer(d)
	t.Cleanup(server.Close)

	return "tcp://" + strings.TrimPrefix(server.URL, "http://")
}

// Open connects to the daemon.
func (d *Daemon) Open(t *testing.T) *engine.Daemon {
	t.Helper()

	endpoint, err := engine.Settings{
		Host: d.Start(t), Variable: func(string) string { return "" },
	}.Resolve()
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	daemon, err := engine.Open(t.Context(), endpoint)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	return daemon
}

// Before calls something before each request, which may change the daemon.
func (d *Daemon) Before(call func(method, path string)) {
	d.lock.Lock()
	defer d.lock.Unlock()

	d.before = call
}

// After calls something after each request, before it is answered.
func (d *Daemon) After(call func(method, path string)) {
	d.lock.Lock()
	defer d.lock.Unlock()

	d.after = call
}

// Left counts what is still there.
func (d *Daemon) Left() (images, containers, volumes int) {
	d.lock.Lock()
	defer d.lock.Unlock()

	return len(d.Images), len(d.Containers), len(d.Volumes)
}

// Settle waits for the request that is still going on. A test reads the daemon after that, also when a connection broke.
func (d *Daemon) Settle() { d.Changes() }

// Changes lists the requests that change something, in their order.
func (d *Daemon) Changes() []string {
	d.lock.Lock()
	defer d.lock.Unlock()

	return slices.Clone(d.requests)
}

type refusal struct {
	status  int
	message string
}

// ServeHTTP answers one request.
func (d *Daemon) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	path := request.URL.Path
	if strings.HasPrefix(path, "/v1.") {
		path = path[strings.IndexByte(path[1:], '/')+1:]
	}

	d.lock.Lock()
	defer d.lock.Unlock()

	if d.before != nil {
		d.before(request.Method, path)
	}

	if request.Method != http.MethodGet {
		d.requests = append(d.requests, request.Method+" "+path)
	}

	content, refused := d.answer(request, path)

	if d.after != nil {
		d.after(request.Method, path)
	}

	if d.Broken != "" && d.Broken == path {
		refused = &refusal{http.StatusInternalServerError, "out of order"}

		d.Heals--
		if d.Heals == 0 {
			d.Broken = ""
		}
	}

	if refused != nil {
		writer.WriteHeader(refused.status)
		content = map[string]string{"message": refused.message}
	}

	if text, raw := content.([]byte); raw {
		//nolint:errcheck,gosec // it goes to a test
		_, _ = writer.Write(text)

		return
	}

	_ = json.NewEncoder(writer).Encode(content) //nolint:errcheck,errchkjson // the test sees what is missing
}

func missing(what string) *refusal {
	return &refusal{http.StatusNotFound, "No such " + what}
}

func (d *Daemon) answer(request *http.Request, path string) (any, *refusal) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	last := parts[len(parts)-1]
	name := strings.Join(parts[1:max(len(parts)-1, 1)], "/")

	switch {
	case request.Method == http.MethodDelete:
		if request.URL.Query().Get(force) != "0" || request.URL.Query().Get("v") == "1" ||
			parts[0] == images && request.URL.Query().Get("noprune") != "1" {
			return nil, &refusal{http.StatusTeapot, "a removal that takes more than was asked"}
		}

		if d.Deaf {
			return []any{}, nil
		}

		return d.remove(parts[0], strings.Join(parts[1:], "/"))
	case path == "/build/prune":
		return d.prune(request)
	case last == "tag":
		return d.tag(name, request.URL.Query().Get("repo")+":"+request.URL.Query().Get("tag"))
	default:
		return d.look(path, parts[0], name, last)
	}
}

func (d *Daemon) look(path, kind, name, what string) (any, *refusal) {
	switch path {
	case "/version":
		return d.Version, nil
	case "/info":
		return d.info(), nil
	case "/system/df":
		return d.usage(), nil
	case "/services":
		return d.services(), nil
	case "/events":
		return d.events(), nil
	case "/images/json":
		return d.images(), nil
	case "/containers/json":
		return d.containers(), nil
	case "/plugins":
		return make([]struct{}, d.Plugins), nil
	default:
		return d.object(kind, name, what)
	}
}

func (d *Daemon) object(kind, name, what string) (any, *refusal) {
	switch kind {
	case images:
		image := d.image(name)
		if image == nil {
			return nil, missing("image: " + name)
		}

		if what == "history" {
			return image.history(), nil
		}

		return image.describe(), nil
	case "containers":
		container := d.container(name)
		if container == nil {
			return nil, missing("container: " + name)
		}

		if what == "logs" {
			return container.log(), nil
		}

		return container.describe(), nil
	case "distribution":
		return d.published(name)
	default:
		return nil, missing("page")
	}
}

func (d *Daemon) published(name string) (any, *refusal) {
	if d.Busy {
		return nil, &refusal{http.StatusInternalServerError, cmp.Or(d.Says, "toomanyrequests: You have reached your pull rate limit")}
	}

	if digest := d.Registry[name]; digest != "" {
		return map[string]any{"Descriptor": map[string]string{"digest": digest}}, nil
	}

	return nil, &refusal{http.StatusUnauthorized, "denied: requested access to the resource is denied"}
}

func (d *Daemon) info() map[string]any {
	info := map[string]any{"ServerVersion": d.Version["Version"], "Driver": "overlay2", "SystemTime": Now()}
	if len(d.Services) > 0 || d.Worker {
		info["Swarm"] = map[string]any{"LocalNodeState": "active", "ControlAvailable": !d.Worker}
	}

	if d.Containerd {
		info["Driver"] = "overlayfs"
		info["DriverStatus"] = [][2]string{{"driver-type", "io.containerd.snapshotter.v1"}}
	}

	return info
}

func (d *Daemon) services() []map[string]any {
	services := make([]map[string]any, 0, len(d.Services))

	for _, service := range d.Services {
		container := map[string]any{
			"Image": service.Image, "Mounts": []map[string]string{{kindKey: "volume", "Source": service.Volume}},
		}
		services = append(services, map[string]any{"Spec": map[string]any{
			nameKey: service.Name, "TaskTemplate": map[string]any{"ContainerSpec": container},
		}})
	}

	return services
}

func (d *Daemon) events() []byte {
	var text []byte

	for _, event := range d.Events {
		text = fmt.Appendf(text, `{"Type":"image","Action":%q,"Actor":{"ID":%q},"timeNano":%d}`+"\n",
			event.Action, event.ID, event.When.UnixNano())
	}

	return text
}

// image finds an image. In the store of containerd a name with a tag and a hash means the image that has both.
func (d *Daemon) image(reference string) *Image {
	if name, hash, exact := strings.Cut(reference, "@"); exact && d.Containerd {
		for _, image := range d.Images {
			if image.ID == hash && slices.Contains(image.Names, name) {
				return image
			}
		}
	}

	for _, image := range d.Images {
		if image.ID == reference || slices.Contains(image.Names, reference) || slices.Contains(image.Digests, reference) {
			return image
		}
	}

	return nil
}

func (d *Daemon) container(id string) *Container {
	for _, container := range d.Containers {
		if container.ID == id {
			return container
		}
	}

	return nil
}

func (d *Daemon) sizes(image *Image) (size, shared int64) {
	for index, layer := range image.Layers {
		amount := layer.Files
		if d.Containerd {
			amount += layer.Archive
		}

		size += amount

		if slices.ContainsFunc(d.Images, func(other *Image) bool {
			return other != image && len(other.Layers) > index && slices.Equal(other.Layers[:index+1], image.Layers[:index+1])
		}) {
			shared += amount
		}
	}

	return size + image.Foreign, shared
}

func (d *Daemon) images() []map[string]any {
	list := make([]map[string]any, 0, len(d.Images))

	for _, image := range d.Images {
		size, shared := d.sizes(image)
		list = append(list, map[string]any{
			"Id": image.ID, "ParentId": image.Parent, "RepoTags": image.Names, "RepoDigests": image.Digests,
			created: image.Created.Unix(), bytes: size, "SharedSize": shared, "Containers": d.Claims[image.ID], labels: image.Labels,
		})
	}

	return list
}

func (i *Image) describe() map[string]any {
	hashes := make([]string, 0, len(i.Layers))
	for _, layer := range i.Layers {
		hashes = append(hashes, layer.Hash)
	}

	identity := map[string]any{}
	if i.Built {
		identity["Build"] = []map[string]any{{"Ref": "x", "CreatedAt": i.BuiltAt}}
	}

	if i.Pulled {
		identity["Pull"] = []map[string]string{{"Repository": "docker.io/library/x"}}
	}

	return map[string]any{
		"Id": i.ID, "RepoTags": i.Names, "RepoDigests": i.Digests, "Identity": identity,
		"RootFS": map[string]any{"Layers": hashes}, created: i.Created.Format(time.RFC3339Nano), "Metadata": map[string]any{"LastTagTime": i.Tagged},
	}
}

func (i *Image) history() []map[string]any {
	steps := make([]map[string]any, 0, len(i.Layers)+len(i.Settings))
	for _, layer := range i.Layers {
		steps = append(steps, map[string]any{"CreatedBy": layer.Step, bytes: layer.Files})
	}

	for _, setting := range i.Settings {
		steps = append(steps, map[string]any{"CreatedBy": setting, bytes: 0})
	}

	for index := range steps {
		steps[index][created] = i.Created.Unix()
	}

	if len(steps) > 0 && !i.Below.IsZero() {
		steps[0][created] = i.Below.Unix()
	}

	slices.Reverse(steps)

	return steps
}

func (d *Daemon) containers() []map[string]any {
	containers := make([]map[string]any, 0, len(d.Containers))

	for _, container := range d.Containers {
		mounts := make([]map[string]string, 0, len(container.Volumes))
		for _, name := range container.Volumes {
			mounts = append(mounts, map[string]string{kindKey: "volume", nameKey: name})
		}

		for _, name := range container.Images {
			mounts = append(mounts, map[string]string{kindKey: "image", nameKey: name})
		}

		below := int64(0)

		if image := d.image(container.Image); image != nil {
			for _, layer := range image.Layers {
				below += layer.Files
			}
		} else {
			below = 1e6
		}

		containers = append(containers, map[string]any{
			"Id": container.ID, "Names": []string{"/" + container.Name}, "Image": "as it was named", "ImageID": container.Image,
			labels: container.Labels, "State": container.State, created: container.Started.Unix(),
			"SizeRw": container.Written, "SizeRootFs": container.Written + below, "Mounts": mounts,
		})
	}

	return containers
}

func (c *Container) describe() map[string]any {
	driver := c.Driver
	if driver == "" {
		driver = "json-file"
	}

	return map[string]any{
		"State":      map[string]any{"Status": c.State, "StartedAt": c.Started, "FinishedAt": c.Finished},
		"HostConfig": map[string]any{"LogConfig": map[string]any{"Type": driver}},
	}
}

func (c *Container) log() []byte {
	const headerSize, lengthField = 8, 4

	var text []byte

	for _, line := range c.Log {
		line = "2026-01-02T03:04:05.123456789Z " + line + "\n"

		header := make([]byte, headerSize)
		header[0] = 1
		binary.BigEndian.PutUint32(header[lengthField:], uint32(len(line))) //nolint:gosec // lines are short
		text = append(append(text, header...), line...)
	}

	return text
}

func (d *Daemon) usage() map[string]any {
	volumes := make([]map[string]any, 0, len(d.Volumes))

	for _, volume := range d.Volumes {
		driver := volume.Driver
		if driver == "" {
			driver = "local"
		}

		volumes = append(volumes, map[string]any{
			nameKey: volume.Name, "Driver": driver, "CreatedAt": volume.Created.Format(time.RFC3339), labels: volume.Labels,
			"Options": volume.Options, "UsageData": map[string]int{bytes: int(volume.Size), "RefCount": len(d.users(volume.Name)) + d.Claims[volume.Name]},
		})
	}

	return map[string]any{
		"Images": d.images(), "Containers": d.containers(), "Volumes": volumes, "BuildCache": d.Records,
	}
}

func (d *Daemon) users(volume string) []*Container {
	return slices.DeleteFunc(slices.Clone(d.Containers), func(container *Container) bool {
		return !slices.Contains(container.Volumes, volume)
	})
}

func (d *Daemon) tag(id, name string) (any, *refusal) {
	image := d.image(id)
	if image == nil {
		return nil, missing("image: " + id)
	}

	if holder := d.image(name); holder != nil {
		holder.Names = without(holder.Names, name)
	}

	image.Names = append(image.Names, name)

	return struct{}{}, nil
}

func without(names []string, name string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(one string) bool { return one == name })
}

func (d *Daemon) remove(kind, name string) (any, *refusal) {
	switch kind {
	case images:
		return d.removeImage(name)
	case "containers":
		container := d.container(name)
		if container == nil {
			return nil, missing("container: " + name)
		}

		if container.State == "running" {
			return nil, &refusal{http.StatusConflict, "cannot remove container: container is running"}
		}

		d.Containers = slices.DeleteFunc(d.Containers, func(one *Container) bool { return one == container })
	default:
		if len(d.users(name)) > 0 {
			return nil, &refusal{http.StatusConflict, "remove " + name + ": volume is in use"}
		}

		if !slices.ContainsFunc(d.Volumes, func(one *Volume) bool { return one.Name == name }) {
			return nil, missing("volume: " + name)
		}

		d.Volumes = slices.DeleteFunc(d.Volumes, func(one *Volume) bool { return one.Name == name })
	}

	return struct{}{}, nil
}

// without returns the names that are left without one. The hashes of a repository go with its last tag.
func (i *Image) without(name string) (names, digests []string) {
	names, digests = without(i.Names, name), without(i.Digests, name)
	if strings.Contains(name, "@") {
		return names, digests
	}

	repository := name[:strings.LastIndexByte(name, ':')+1]
	if !slices.ContainsFunc(names, func(other string) bool { return strings.HasPrefix(other, repository) }) {
		digests = slices.DeleteFunc(digests, func(other string) bool {
			return strings.HasPrefix(other, strings.TrimSuffix(repository, ":")+"@")
		})
	}

	return names, digests
}

// removeImage takes one name. With the last name the image goes, unless a container uses it. By its ID an image goes that
// has no names in two repositories, and no two tags.
func (d *Daemon) removeImage(name string) (any, *refusal) {
	image := d.image(name)
	if image == nil {
		return nil, missing("image: " + name)
	}

	name = d.plainName(image, name)
	if name == image.ID && image.several() {
		return nil, &refusal{http.StatusConflict, "conflict: image is referenced in multiple repositories"}
	}

	// The store of containerd shows the hash of a repository for every image there, and it takes all names with it.
	shown := d.Containerd && strings.Contains(name, "@") && !slices.Contains(image.Names, name)

	names, digests := image.without(name)
	if name != image.ID && !shown && len(names)+len(digests) > 0 {
		image.Names, image.Digests = names, digests

		return []map[string]string{{"Untagged": name}}, nil
	}

	return d.drop(image)
}

// plainName drops the condition from a name. Only the store of containerd knows one.
func (d *Daemon) plainName(image *Image, name string) string {
	tag, _, _ := strings.Cut(name, "@")
	if d.Containerd && slices.Contains(image.Names, tag) {
		return tag
	}

	return name
}

func (d *Daemon) drop(image *Image) (any, *refusal) {
	if slices.ContainsFunc(d.Containers, func(one *Container) bool { return one.Image == image.ID }) {
		return nil, &refusal{http.StatusConflict, "conflict: a container is using its referenced image"}
	}

	d.Images = slices.DeleteFunc(d.Images, func(one *Image) bool { return one == image })
	steps := []map[string]string{{"Deleted": image.ID}}

	for _, name := range image.Names {
		steps = append(steps, map[string]string{"Untagged": name})
	}

	return steps, nil
}

// several tells whether the names are more than one tag with the hashes of its repository.
func (i *Image) several() bool {
	repositories := make(map[string]bool)

	for _, name := range i.Names {
		repositories[name[:strings.LastIndexByte(name, ':')]] = true
	}

	for _, name := range i.Digests {
		repository, _, _ := strings.Cut(name, "@")
		repositories[repository] = true
	}

	return len(i.Names) > 1 || len(repositories) > 1
}

func (d *Daemon) prune(request *http.Request) (any, *refusal) {
	cutoff, err := until(request)
	if err != nil {
		return nil, &refusal{http.StatusBadRequest, err.Error()}
	}

	all := request.URL.Query().Get("all") == "1"
	deleted := []string{}

	for before := -1; before != len(deleted); {
		before = len(deleted)
		left := make([]*Record, 0, len(d.Records))

		for _, record := range d.Records {
			below := slices.ContainsFunc(d.Records, func(other *Record) bool { return slices.Contains(other.Parents, record.ID) })
			if below || record.InUse || record.Shared && !all || record.LastUsedAt != nil && record.LastUsedAt.Unix() > cutoff {
				left = append(left, record)
			} else {
				deleted = append(deleted, record.ID)
			}
		}

		d.Records = left
	}

	return map[string]any{"CachesDeleted": deleted, "SpaceReclaimed": 1}, nil
}

func until(request *http.Request) (int64, error) {
	var filters map[string]map[string]bool
	if err := json.Unmarshal([]byte(request.URL.Query().Get("filters")), &filters); err != nil {
		return 0, fmt.Errorf("filters: %w", err)
	}

	for text := range filters["until"] {
		length, err := time.ParseDuration(text)
		if err != nil {
			return 0, fmt.Errorf("until: %w", err)
		}

		return Now().Add(-length).Unix(), nil
	}

	return 0, nil
}
