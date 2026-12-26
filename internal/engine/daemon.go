package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/umpty/layerdust/internal/plain"
)

const (
	oldestVersion = 41
	newestVersion = 57
	answerLimit   = 512 << 20
	force         = "force"

	sharedSizeVersion    = 42
	manifestsVersion     = 47
	platformVersion      = 49
	verboseUsageVersion  = 52
	usageByObjectVersion = 42
)

var (
	errOld      = errors.New("is older than Docker 20.10")
	errNew      = errors.New("no longer answers to the interface this program knows, use a newer version of it")
	errVersion  = errors.New("reports a version that cannot be read")
	errPodman   = errors.New("is Podman, which stores and removes in another way")
	errWindows  = errors.New("keeps Windows containers, which this program does not know")
	errTime     = errors.New("the daemon does not tell what time it is")
	errLong     = errors.New("the answer of the daemon is too long")
	errRedirect = errors.New("the daemon answers with a redirect")
)

// RefusalError is an answer of the daemon that is not a success.
type RefusalError struct {
	// Status is the code of the answer.
	Status int
	// Message is what the daemon says about it.
	Message string
}

// Error returns the message of the daemon.
func (r *RefusalError) Error() string { return r.Message }

// IsMissing tells whether err says that the object does not exist.
func IsMissing(err error) bool {
	refusal, ok := errors.AsType[*RefusalError](err)

	return ok && refusal.Status == http.StatusNotFound
}

// Daemon is a connection to a running daemon.
type Daemon struct {
	// Address is where it listens.
	Address string
	// Info is what it says about itself.
	Info Info

	client  *http.Client
	base    *url.URL
	version int
}

// Open connects to the daemon and refuses one that this program does not understand.
func Open(ctx context.Context, endpoint Endpoint) (*Daemon, error) {
	carrier, base := endpoint.transport()
	daemon := &Daemon{
		Address: endpoint.Address,
		base:    base,
		client: &http.Client{
			Transport:     carrier,
			CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect },
		},
	}

	var version Version
	if err := daemon.get(ctx, "/version", nil, &version); err != nil {
		return nil, fmt.Errorf("no answer from the daemon at %s: %w", endpoint.Address, err)
	}

	if err := daemon.negotiate(&version); err != nil {
		return nil, fmt.Errorf("the daemon at %s %w", endpoint.Address, err)
	}

	if err := daemon.get(ctx, "/info", nil, &daemon.Info); err != nil {
		return nil, fmt.Errorf("ask the daemon about itself: %w", err)
	}

	if daemon.Info.SystemTime.Unix() <= 0 {
		return nil, errTime
	}

	return daemon, nil
}

func (d *Daemon) negotiate(version *Version) error {
	for _, component := range version.Components {
		if strings.HasPrefix(component.Name, "Podman") {
			return errPodman
		}
	}

	if version.Os == "windows" {
		return errWindows
	}

	newest, err := minor(version.APIVersion)
	if err != nil {
		return err
	}

	if newest < oldestVersion {
		return errOld
	}

	if version.MinAPIVersion != "" {
		oldest, err := minor(version.MinAPIVersion)
		if err != nil {
			return err
		}

		if oldest > newestVersion {
			return errNew
		}
	}

	d.version = min(newest, newestVersion)

	return nil
}

func minor(version string) (int, error) {
	text, found := strings.CutPrefix(version, "1.")
	if !found {
		return 0, errVersion
	}

	number, err := strconv.Atoi(text)
	if err != nil || number < 0 {
		return 0, errVersion
	}

	return number, nil
}

// Usage lists everything that takes space, with its size. It reads the disk of the daemon, which can take minutes.
func (d *Daemon) Usage(ctx context.Context) (Usage, error) {
	query := url.Values{}
	if d.version >= verboseUsageVersion {
		query.Set("verbose", "1")
	}

	var answer usageAnswer
	if err := d.getSteady(ctx, "/system/df", query, &answer); err != nil {
		return Usage{}, fmt.Errorf("ask the daemon what takes space: %w", err)
	}

	return answer.usage(), nil
}

// Volumes lists the volumes with their sizes.
func (d *Daemon) Volumes(ctx context.Context) ([]Volume, error) {
	query := url.Values{}
	if d.version >= usageByObjectVersion {
		query.Set("type", "volume")
	}

	if d.version >= verboseUsageVersion {
		query.Set("verbose", "1")
	}

	var answer usageAnswer
	if err := d.getSteady(ctx, "/system/df", query, &answer); err != nil {
		return nil, fmt.Errorf("ask the daemon for the volumes: %w", err)
	}

	return answer.usage().Volumes, nil
}

// Images lists all images, also the steps that the classic builder left.
func (d *Daemon) Images(ctx context.Context) ([]ImageSummary, error) {
	query := url.Values{"all": {"1"}}
	if d.version >= sharedSizeVersion {
		query.Set("shared-size", "1")
	}

	if d.version >= manifestsVersion {
		query.Set("manifests", "1")
	}

	var images []ImageSummary
	if err := d.getSteady(ctx, "/images/json", query, &images); err != nil {
		return nil, fmt.Errorf("ask the daemon for the images: %w", err)
	}

	return images, nil
}

// Image describes one image, for one platform when that is given and the daemon can.
func (d *Daemon) Image(ctx context.Context, reference string, platform *Platform) (Image, error) {
	var image Image

	query, err := d.platform(platform)
	if err != nil {
		return image, err
	}

	if err := d.get(ctx, "/images/"+url.PathEscape(reference)+"/json", query, &image); err != nil {
		return image, fmt.Errorf("ask the daemon for the image %s: %w", reference, err)
	}

	return image, nil
}

// History lists the steps an image was made in, the last one first.
func (d *Daemon) History(ctx context.Context, reference string, platform *Platform) ([]Step, error) {
	query, err := d.platform(platform)
	if err != nil {
		return nil, err
	}

	var steps []Step
	if err := d.get(ctx, "/images/"+url.PathEscape(reference)+"/history", query, &steps); err != nil {
		return nil, fmt.Errorf("ask the daemon for the history of the image %s: %w", reference, err)
	}

	return steps, nil
}

// KnowsVariants tells whether the daemon lists the platforms of an image.
func (d *Daemon) KnowsVariants() bool { return d.version >= manifestsVersion }

// KnowsPlatforms tells whether the daemon describes each platform of an image apart.
func (d *Daemon) KnowsPlatforms() bool { return d.version >= platformVersion }

func (d *Daemon) platform(platform *Platform) (url.Values, error) {
	if platform == nil || !d.KnowsPlatforms() {
		return url.Values{}, nil
	}

	text, err := json.Marshal(platform)
	if err != nil {
		return nil, fmt.Errorf("write a platform: %w", err)
	}

	return url.Values{"platform": {string(text)}}, nil
}

// Containers lists all containers, also stopped ones, without their sizes.
func (d *Daemon) Containers(ctx context.Context) ([]ContainerSummary, error) {
	var containers []ContainerSummary
	if err := d.get(ctx, "/containers/json", url.Values{"all": {"1"}}, &containers); err != nil {
		return nil, fmt.Errorf("ask the daemon for the containers: %w", err)
	}

	return containers, nil
}

// Container describes one container.
func (d *Daemon) Container(ctx context.Context, id string) (Container, error) {
	var container Container
	if err := d.get(ctx, "/containers/"+url.PathEscape(id)+"/json", nil, &container); err != nil {
		return container, fmt.Errorf("ask the daemon for the container %s: %w", id, err)
	}

	return container, nil
}

// Log returns the log of a container as the daemon sends it. The caller closes it.
func (d *Daemon) Log(ctx context.Context, id string) (io.ReadCloser, error) {
	query := url.Values{"stdout": {"1"}, "stderr": {"1"}, "timestamps": {"1"}}

	answer, err := d.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/logs", query)
	if err != nil {
		return nil, fmt.Errorf("read the log of the container %s: %w", id, err)
	}

	return answer.Body, nil
}

// Plugins counts the installed plugins.
func (d *Daemon) Plugins(ctx context.Context) (int, error) {
	var plugins []struct{}
	if err := d.get(ctx, "/plugins", nil, &plugins); err != nil {
		return 0, fmt.Errorf("ask the daemon for the plugins: %w", err)
	}

	return len(plugins), nil
}

// Services lists the services of a swarm, which only its managers know.
func (d *Daemon) Services(ctx context.Context) ([]Service, error) {
	if !d.Info.Swarm.ControlAvailable {
		return nil, nil
	}

	var services []Service
	if err := d.get(ctx, "/services", nil, &services); err != nil {
		return nil, fmt.Errorf("ask the daemon for the services: %w", err)
	}

	return services, nil
}

// Events lists what happened to images since a moment, as far as the daemon remembers.
func (d *Daemon) Events(ctx context.Context, since time.Time) ([]Event, error) {
	query := url.Values{
		"since": {strconv.FormatInt(since.Unix(), 10)}, "until": {strconv.FormatInt(d.Info.SystemTime.Unix(), 10)},
		"filters": {`{"type":{"image":true}}`},
	}

	answer, err := d.do(ctx, http.MethodGet, "/events", query)
	if err != nil {
		return nil, fmt.Errorf("ask the daemon what happened: %w", err)
	}

	// Everything was read before, or the fault is told already.
	defer answer.Body.Close() //nolint:errcheck // see above

	var events []Event

	decoder := json.NewDecoder(io.LimitReader(answer.Body, answerLimit))

	for {
		var event Event
		if err := decoder.Decode(&event); errors.Is(err, io.EOF) {
			return events, nil
		} else if err != nil {
			return nil, fmt.Errorf("read what happened: %w", err)
		}

		events = append(events, event)
	}
}

// Published asks the registry, through the daemon, which image a reference names now.
func (d *Daemon) Published(ctx context.Context, reference string) (string, error) {
	var answer struct{ Descriptor Descriptor }
	if err := d.get(ctx, "/distribution/"+escapeReference(reference)+"/json", nil, &answer); err != nil {
		return "", fmt.Errorf("ask the registry for %s: %w", reference, err)
	}

	return answer.Descriptor.Digest, nil
}

// Tag gives an image one more name.
func (d *Daemon) Tag(ctx context.Context, id, repository, tag string) error {
	path := "/images/" + url.PathEscape(id) + "/tag"
	if err := d.change(ctx, http.MethodPost, path, url.Values{"repo": {repository}, "tag": {tag}}, nil); err != nil {
		return fmt.Errorf("name the image %s: %w", id, err)
	}

	return nil
}

// Removed is what the removal of an image did.
type Removed struct {
	// Names are the ones that went.
	Names []string
	// Image tells whether an image went, and not only names.
	Image bool
}

// RemoveImage takes one name from an image, and removes the image when that was the last one. By its ID it removes an image
// that has no more than one name. It leaves the parents of the image, and refuses when a container uses it.
func (d *Daemon) RemoveImage(ctx context.Context, reference string) (Removed, error) {
	var (
		removed Removed
		steps   []struct {
			Untagged string `json:"Untagged"`
			Deleted  string `json:"Deleted"`
		}
	)

	path := "/images/" + escapeReference(reference)
	if err := d.change(ctx, http.MethodDelete, path, url.Values{"noprune": {"1"}, force: {"0"}}, &steps); err != nil {
		return removed, fmt.Errorf("remove the image %s: %w", reference, err)
	}

	for _, step := range steps {
		removed.Image = removed.Image || step.Deleted != ""

		if step.Untagged != "" {
			removed.Names = append(removed.Names, step.Untagged)
		}
	}

	return removed, nil
}

// RemoveContainer removes a container that does not run, and leaves its volumes.
func (d *Daemon) RemoveContainer(ctx context.Context, id string) error {
	path := "/containers/" + url.PathEscape(id)
	if err := d.change(ctx, http.MethodDelete, path, url.Values{"v": {"0"}, force: {"0"}}, nil); err != nil {
		return fmt.Errorf("remove the container %s: %w", id, err)
	}

	return nil
}

// RemoveVolume removes a volume that no container uses.
func (d *Daemon) RemoveVolume(ctx context.Context, name string) error {
	path := "/volumes/" + url.PathEscape(name)
	if err := d.change(ctx, http.MethodDelete, path, url.Values{force: {"0"}}, nil); err != nil {
		return fmt.Errorf("remove the volume %s: %w", name, err)
	}

	return nil
}

// Reach says how far removing build cache goes.
type Reach int

const (
	// Unshared leaves what an image also holds.
	Unshared Reach = iota
	// Everything also takes the copies of what an image holds.
	Everything
)

// PruneCache removes the build cache that was not used for some time and that no build uses now. The time is sent as a
// length, because older daemons refuse a moment.
func (d *Daemon) PruneCache(ctx context.Context, unused time.Duration, reach Reach) (Pruned, error) {
	seconds := int64(math.Ceil(unused.Seconds()))

	filters, err := json.Marshal(map[string]map[string]bool{"until": {strconv.FormatInt(seconds, 10) + "s": true}})
	if err != nil {
		return Pruned{}, fmt.Errorf("write a filter: %w", err)
	}

	query := url.Values{"filters": {string(filters)}}
	if reach == Everything {
		query.Set("all", "1")
	}

	var pruned Pruned
	if err := d.change(ctx, http.MethodPost, "/build/prune", query, &pruned); err != nil {
		return Pruned{}, fmt.Errorf("remove build cache: %w", err)
	}

	return pruned, nil
}

// getSteady asks for a list with sizes. A daemon fails at that when something disappears while it reads, so it is asked
// again.
func (d *Daemon) getSteady(ctx context.Context, path string, query url.Values, into any) error {
	const tries, pause = 4, 300 * time.Millisecond

	for try := 1; ; try++ {
		err := d.get(ctx, path, query, into)
		if _, refused := errors.AsType[*RefusalError](err); !refused || try == tries {
			return err
		}

		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return fmt.Errorf("stopped: %w", context.Cause(ctx))
		}
	}
}

func (d *Daemon) get(ctx context.Context, path string, query url.Values, into any) error {
	return d.change(ctx, http.MethodGet, path, query, into)
}

func (d *Daemon) change(ctx context.Context, method, path string, query url.Values, into any) (err error) {
	answer, err := d.do(ctx, method, path, query)
	if err != nil {
		return err
	}

	defer func() {
		if closed := answer.Body.Close(); err == nil && closed != nil {
			err = fmt.Errorf("end the answer: %w", closed)
		}
	}()

	body := &io.LimitedReader{R: answer.Body, N: answerLimit}

	if into == nil {
		if _, err := io.Copy(io.Discard, body); err != nil {
			return fmt.Errorf("read the answer: %w", err)
		}

		return nil
	}

	if err := json.NewDecoder(body).Decode(into); err != nil {
		if body.N <= 0 {
			return errLong
		}

		return fmt.Errorf("read the answer: %w", err)
	}

	return nil
}

func (d *Daemon) do(ctx context.Context, method, path string, query url.Values) (*http.Response, error) {
	prefix := ""
	if d.version > 0 {
		prefix = "/v1." + strconv.Itoa(d.version)
	}

	address := d.base.String() + prefix + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}

	request, err := http.NewRequestWithContext(ctx, method, address, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("write the request: %w", err)
	}

	answer, err := d.client.Do(request)
	if err != nil {
		// The address in the error of the client is made up for a socket, and long.
		if fault, ok := errors.AsType[*url.Error](err); ok {
			err = fault.Err
		}

		return nil, err
	}

	if answer.StatusCode < http.StatusOK || answer.StatusCode >= http.StatusMultipleChoices {
		return nil, errors.Join(refusal(answer), answer.Body.Close())
	}

	return answer, nil
}

func refusal(answer *http.Response) error {
	text, err := io.ReadAll(io.LimitReader(answer.Body, messageLimit))
	if err != nil {
		text = nil
	}

	var body struct {
		Message string `json:"message"`
	}

	if err := json.Unmarshal(text, &body); err != nil || body.Message == "" {
		body.Message = "the daemon answers " + answer.Status
	}

	return &RefusalError{Status: answer.StatusCode, Message: plain.Lines(body.Message)}
}

// escapeReference keeps the slashes of an image name, which the daemon expects as they are.
func escapeReference(reference string) string {
	return strings.ReplaceAll(url.PathEscape(reference), "%2F", "/")
}
