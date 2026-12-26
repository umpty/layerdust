package main_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	buildCommand = "build"
	cleanCommand = "clean"
	imageOption  = "--image"
	volumeOption = "--volume"
	yesOption    = "--yes"
	quietOption  = "--quiet"
	localName    = "local"
	goneName     = "gone"
)

type amount struct {
	Low     int64 `json:"frees_at_least"`
	High    int64 `json:"frees_at_most"`
	Unknown int   `json:"unknown_layers"`
}

type item struct {
	amount

	Kind     string   `json:"kind"`
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Names    []string `json:"names"`
	Projects []string `json:"projects"`
	Size     int64    `json:"size"`
	LogSize  int64    `json:"log_size"`
	Count    int      `json:"count"`
	Verdict  string   `json:"verdict"`
	Reason   string   `json:"reason"`
	Removed  bool     `json:"removed"`
	Kept     string   `json:"kept"`
	Pullable *bool    `json:"pullable"`
	Already  bool     `json:"already"`
}

type project struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Size  int64  `json:"size"`
}

type answer struct {
	amount

	Sizes      map[string]int64 `json:"sizes"`
	UpTo       []string         `json:"up_to"`
	Projects   []project        `json:"projects"`
	Unneeded   amount           `json:"unneeded"`
	Items      []*item          `json:"items"`
	Unmeasured []string         `json:"unmeasured"`
}

// oneAtATime keeps the tests from changing the only daemon under each other.
//
//nolint:gochecknoglobals // it guards a daemon that all tests share
var oneAtATime sync.Mutex

// lab is a daemon that exists for these tests only.
type lab struct {
	t       *testing.T
	rest    int64
	base    string
	address string
	binary  string
	home    string
	// changes guards what a test does and notes between two requests.
	changes sync.Mutex
}

// newLab refuses every daemon that does not carry the label of a test daemon, because the tests remove things.
func newLab(t *testing.T) *lab {
	t.Helper()

	address := os.Getenv("LAYERDUST_DAEMON")
	if address == "" {
		t.Skip("LAYERDUST_DAEMON is not set: start a daemon for tests with scripts/daemon")
	}

	oneAtATime.Lock()
	t.Cleanup(oneAtATime.Unlock)

	lab := &lab{t: t, address: address, binary: build(t), home: t.TempDir()}
	lab.plugins()

	if labels := lab.docker("info", "--format", "{{.Labels}}"); !strings.Contains(labels, "layerdust.test=1") {
		t.Fatalf("%s is not a daemon for tests: its labels are %s", address, labels)
	}

	lab.base = lab.pull("alpine:3.20")
	lab.empty()

	return lab
}

// pull gets an official image from the first registry that gives it, because each of them limits what a worker may ask.
func (l *lab) pull(name string) string {
	l.t.Helper()

	var refusals []string

	for _, registry := range []string{"mirror.gcr.io/library/", "public.ecr.aws/docker/library/", "docker.io/library/"} {
		output, err := l.try("pull", quietOption, registry+name)
		if err == nil {
			return registry + name
		}

		refusals = append(refusals, output)
	}

	l.t.Fatalf("pull %s:\n%s", name, strings.Join(refusals, "\n"))

	return ""
}

// plugins lets docker find its own parts, which Docker Desktop keeps in the home directory, and nothing else from there.
func (l *lab) plugins() {
	l.t.Helper()

	home, err := os.UserHomeDir()
	if err != nil {
		l.t.Fatalf("find the home directory: %v", err)
	}

	settings, err := json.Marshal(map[string][]string{"cliPluginsExtraDirs": {filepath.Join(home, ".docker", "cli-plugins")}})
	if err != nil {
		l.t.Fatalf("write the docker settings: %v", err)
	}

	if err := os.Mkdir(filepath.Join(l.home, ".docker"), 0o700); err != nil {
		l.t.Fatalf("make the docker settings: %v", err)
	}

	if err := os.WriteFile(filepath.Join(l.home, ".docker", "config.json"), settings, 0o600); err != nil {
		l.t.Fatalf("write the docker settings: %v", err)
	}
}

func (l *lab) environment() []string {
	return []string{"HOME=" + l.home, "PATH=" + os.Getenv("PATH"), "GOCOVERDIR=" + os.Getenv("GOCOVERDIR"), "DOCKER_CLI_HINTS=false"}
}

func (l *lab) try(arguments ...string) (string, error) {
	return l.shell("docker", append([]string{hostOption, l.address}, arguments...)...)
}

func (l *lab) shell(name string, arguments ...string) (string, error) {
	command := exec.CommandContext(l.t.Context(), name, arguments...)
	command.Env = l.environment()
	output, err := command.CombinedOutput()

	return strings.TrimSpace(string(output)), err
}

func (l *lab) docker(arguments ...string) string {
	l.t.Helper()

	output, err := l.try(arguments...)
	if err != nil {
		l.t.Fatalf("docker %s: %v\n%s", strings.Join(arguments, " "), err, output)
	}

	return output
}

func (l *lab) image(name, content string) {
	l.t.Helper()
	l.build([]string{buildCommand, quietOption, "--tag", name}, content)
}

func (l *lab) run(arguments ...string) (stdout, stderr string, code int) {
	l.t.Helper()

	return l.runAt(l.address, arguments...)
}

func (l *lab) runAt(address string, arguments ...string) (stdout, stderr string, code int) {
	l.t.Helper()

	var out, faults strings.Builder

	command := exec.CommandContext(l.t.Context(), l.binary, append([]string{hostOption, address}, arguments...)...)
	command.Env = l.environment()
	command.Stdout = &out
	command.Stderr = &faults
	code = exitCode(l.t, run(command))

	// The test reads next what was noted in there.
	l.changes.Lock()
	defer l.changes.Unlock()

	return out.String(), faults.String(), code
}

func (l *lab) ask(arguments ...string) answer {
	l.t.Helper()

	stdout, stderr, code := l.run(append(arguments, "--json", "--log-limit", "64M")...)
	if code != 0 {
		l.t.Fatalf("layerdust %s: exit code %d\n%s%s", strings.Join(arguments, " "), code, stderr, stdout)
	}

	return l.read(stdout)
}

func (l *lab) read(text string) answer {
	l.t.Helper()

	var found answer
	if err := json.Unmarshal([]byte(text), &found); err != nil {
		l.t.Fatalf("read the answer: %v\n%s", err, text)
	}

	return found
}

// disk runs a command in a container that sees the files of the daemon under /disk.
func (l *lab) disk(command string) string {
	l.t.Helper()

	return l.docker("run", "--rm", volumeOption, "/var/lib/docker:/disk:ro", l.base, "sh", "-c", command)
}

// used is what the daemon has on its disk, measured there and not by the daemon. It waits until that is stable, because
// the daemon removes files after it answers.
func (l *lab) used() int64 {
	l.t.Helper()

	const tries, stable = 20, 40_000

	last := int64(-1)

	for range tries {
		text := l.disk("du -xsk /disk 2> /dev/null || true")

		blocks, err := strconv.ParseInt(strings.Fields(text)[0], 10, 64)
		if err != nil {
			l.t.Fatalf("read du: %v\n%s", err, text)
		}

		now := blocks << 10
		if last >= 0 && max(now-last, last-now) < stable {
			return now
		}

		last = now

		time.Sleep(time.Second)
	}

	l.t.Fatal("the disk of the daemon does not come to rest")

	return 0
}

// cleaned removes and compares what was promised with what came free.
func (l *lab) cleaned(what string, arguments ...string) {
	l.t.Helper()

	arguments = append([]string{cleanCommand}, arguments...)
	promised := l.ask(append(arguments, "--dry-run")...)
	before := l.used()
	done := l.ask(append(arguments, yesOption)...)
	freed := before - l.used()

	const slack = 600_000

	l.t.Logf("%-46s promised %10d to %10d, freed %10d", what, promised.Low, promised.High, freed)

	if promised.amount != done.amount {
		l.t.Errorf("%s: the plan says %+v, the run %+v", what, promised.amount, done.amount)
	}

	if freed < promised.Low-slack-promised.Low/50 || freed > promised.High+slack+promised.High/50 {
		l.t.Errorf("%s: promised %d to %d, freed %d", what, promised.Low, promised.High, freed)
	}

	for _, one := range done.Items {
		if !one.Removed {
			l.t.Errorf("%s: %s stays: %s", what, one.Name, one.Kept)
		}
	}
}

// empty takes everything from the daemon but the image that measures.
func (l *lab) empty() {
	l.t.Helper()

	if containers := l.docker("ps", "--all", quietOption); containers != "" {
		l.docker(append([]string{"rm", "--force", "--volumes"}, strings.Fields(containers)...)...)
	}

	for id := range strings.FieldsSeq(l.docker("images", "--all", quietOption, "--no-trunc")) {
		// Some went with another one already.
		if name, err := l.try("inspect", "--type", "image", "--format", "{{join .RepoTags \" \"}}", id); err == nil && name != l.base {
			//nolint:errcheck // the next line shows whether everything is gone
			_, _ = l.try("rmi", "--force", id)
		}
	}

	l.docker("builder", "prune", "--all", "--force")

	if volumes := l.docker("volume", "ls", quietOption); volumes != "" {
		l.docker(append([]string{"volume", "rm"}, strings.Fields(volumes)...)...)
	}

	if left := l.docker("images", "--all", quietOption); strings.Contains(left, "\n") {
		l.t.Fatalf("images are left:\n%s", l.docker("images", "--all"))
	}

	l.rest = l.used() - l.ask().Sizes["total"]
}

func file(name string, megabytes int) string {
	return fmt.Sprintf("dd if=/dev/urandom of=/%s bs=1M count=%d 2>/dev/null", name, megabytes)
}

func (l *lab) exists(kind, name string) bool {
	_, err := l.try("inspect", "--type", kind, name)

	return err == nil
}

func (l *lab) untagged(content string) string {
	l.t.Helper()

	return l.build([]string{buildCommand, quietOption, "--no-cache"}, content)
}

func (l *lab) build(arguments []string, content string) string {
	l.t.Helper()

	folder := l.t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "Dockerfile"), []byte(content), 0o600); err != nil {
		l.t.Fatalf("write a Dockerfile: %v", err)
	}

	lines := strings.Split(l.docker(append(arguments, folder)...), "\n")

	return lines[len(lines)-1]
}

func TestDaemonFreesWhatIsPromised(t *testing.T) {
	t.Parallel()

	lab := newLab(t)

	lab.image("shop-base", "FROM "+lab.base+"\nRUN "+file("common", 30)+"\n")
	lab.image("shop-web", "FROM shop-base\nRUN "+file("web", 12)+"\nWORKDIR /srv\nENV A=1\nRUN "+file("more", 6)+"\n")
	lab.image("shop-job", "FROM shop-base\nRUN "+file("job", 17)+"\nCMD [\"true\"]\n")
	lab.image("text", "FROM "+lab.base+"\nRUN i=0; while [ $i -lt 40 ]; do cat /bin/busybox | od -x > /t$i; i=$((i+1)); done\n")
	lab.image("other", "FROM "+lab.base+"\nRUN --mount=type=cache,target=/c "+file("c/kept", 9)+"; "+file("other", 11)+"\n")
	lab.docker("run", "--name", "talker", "shop-web", "sh", "-c", "i=0; while [ $i -lt 40000 ]; do echo \"line $i <&> \\\"\"; i=$((i+1)); done; "+
		file("written", 8))
	lab.docker("volume", "create", "shop_data")
	lab.docker("run", "--rm", volumeOption, "shop_data:/data", lab.base, "sh", "-c", file("data/rows", 14))

	lab.agrees(5, 2)
	t.Logf("docker system df says\n%s", lab.docker("system", "df"))

	lab.cleaned("an image, while the build cache stays", imageOption, "other")
	lab.cleaned("a container", "--container", "talker")
	lab.cleaned("an image that shares its base", imageOption, "shop-job")
	lab.cleaned("a volume", volumeOption, "shop_data")
	lab.cleaned("all build cache", "--cache-age", "0")
	lab.cleaned("two images with a common base", imageOption, "shop-web", imageOption, "shop-base")
	lab.cleaned("an image without build cache", imageOption, "text")

	lab.cleaned("the build cache of what is gone", "--cache", "--cache-age", "0")

	for _, one := range lab.ask("list").Items {
		if one.Name != lab.base && one.High > 0 {
			t.Errorf("left: %+v", one)
		}
	}
}

func TestDaemonLeavesWhatIsNeeded(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	compose := func(project string) string { return "com.docker.compose.project=" + project }

	lab.image("down-app", "FROM "+lab.base+"\nLABEL "+compose("down")+"\nRUN "+file("app", 2)+"\n")
	lab.docker("volume", "create", "--label", compose("down"), "down_data")
	lab.image("stopped-app", "FROM "+lab.base+"\nRUN "+file("stopped", 2)+"\n")
	lab.docker("run", "--name", "stopped", "--label", compose("up"), "stopped-app", "sh", "-c", "echo hello; "+file("notes", 1))
	lab.docker("run", "--detach", "--name", "running", volumeOption, "/data", lab.base, "sleep", "900")

	unnamed := lab.docker("volume", "create")
	lab.docker("run", "--rm", volumeOption, unnamed+":/data", lab.base, "sh", "-c", file("data/rows", 3))

	digest := lab.docker("inspect", "--type", "image", "--format", "{{index .RepoDigests 0}}", lab.pull("alpine:3.19"))
	lab.docker("rmi", strings.Split(digest, "@")[0]+":3.19")
	lab.docker("pull", quietOption, digest)

	parent := lab.untagged("FROM " + lab.base + "\nRUN " + file("lost", 4) + "\n")

	if entry := lab.entry("down-app:latest"); entry.Verdict != "by name" || !slices.Equal(entry.Projects, []string{"down"}) {
		t.Errorf("down-app: %+v", entry)
	}

	if planned := lab.ask(cleanCommand, "--dry-run"); len(planned.Items) != 0 {
		t.Errorf("a young machine has %d things that are not needed", len(planned.Items))
	}

	done := lab.ask(cleanCommand, yesOption, "--image-age", "0", "--cache-age", "0")
	if len(done.Items) == 0 || lab.exists("image", parent) {
		t.Errorf("the lost image is still there: %+v", done.Items)
	}

	lab.keeps("image", "down-app", "stopped-app", digest, lab.base)
	lab.keeps("container", "stopped", "running")
	lab.keeps("volume", "down_data", unnamed)
	lab.docker("start", "--attach", "stopped")

	for _, refused := range [][]string{{imageOption, "stopped-app"}, {"--container", "running"}, {imageOption, lab.base}} {
		if _, stderr, code := lab.run(append([]string{cleanCommand, yesOption}, refused...)...); code != 1 || !strings.Contains(stderr, "cannot go") {
			t.Errorf("%q: exit code %d, %s", refused, code, stderr)
		}
	}
}

func (l *lab) keeps(kind string, names ...string) {
	l.t.Helper()

	for _, name := range names {
		if !l.exists(kind, name) {
			l.t.Errorf("the %s %s is gone", kind, name)
		}
	}
}

func (l *lab) entry(name string) *item {
	l.t.Helper()

	for _, one := range l.ask("list", "--image-age", "0").Items {
		if one.Name == name || slices.Contains(one.Names, name) || strings.HasPrefix(one.ID, name) {
			return one
		}
	}

	l.t.Fatalf("no %s in the list", name)

	return nil
}

// agrees compares what the program counts with what the disk of the daemon holds, in percent. Before the test there was
// a rest already: the notes of the daemon itself, and what older versions forget to remove.
func (l *lab) agrees(less, more int64) {
	l.t.Helper()

	total, disk := l.ask().Sizes["total"], l.used()-l.rest
	l.t.Logf("counted %d together, and the disk holds %d beside a rest of %d", total, disk, l.rest)

	if total < disk*(100-less)/100-600_000 || total > disk*(100+more)/100+600_000 {
		l.t.Errorf("counted %d together, and the disk holds %d", total, disk)
	}
}

// between puts a server before the daemon that changes something before a certain request.
func (l *lab) between(wait int, change func()) (address string, changed func() bool) {
	l.t.Helper()

	requests := 0

	return l.proxy(func(*http.Request) {
			if requests == wait {
				change()
			}

			requests++
		}), func() bool {
			return requests > wait
		}
}

// proxy puts a server before the daemon. It tells of each request after the plan, before the daemon gets it.
func (l *lab) proxy(before func(request *http.Request)) string {
	l.t.Helper()

	target, err := url.Parse("http://" + strings.TrimPrefix(l.address, "tcp://"))
	if err != nil {
		l.t.Fatalf("parse %s: %v", l.address, err)
	}

	planned := false
	proxy := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewUnstartedServer(nil)
	server.Config.Handler = http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		passed := false

		func() {
			l.changes.Lock()
			defer l.changes.Unlock()

			// A test that fails in here ends without an answer, for which the program would wait.
			defer func() {
				if !passed {
					go server.CloseClientConnections()
				}
			}()

			if planned {
				before(request)
			}

			// The question about plugins is the last one before the plan.
			planned = planned || strings.HasSuffix(request.URL.Path, "/plugins")
			passed = true
		}()
		proxy.ServeHTTP(writer, request)
	})
	server.Start()
	l.t.Cleanup(server.Close)

	return "tcp://" + strings.TrimPrefix(server.URL, "http://")
}

func TestDaemonKeepsWhatComesIntoUse(t *testing.T) {
	t.Parallel()

	lab := newLab(t)

	tag := func(id string) { lab.docker("tag", id, "race:kept") }
	use := func(id string) { lab.docker("create", "--name", "user", id, "true") }

	for _, test := range []struct {
		name   string
		names  []string
		change func(id string)
	}{
		{"a name for an image without one", nil, tag},
		{"a container for an image without a name", nil, use},
		{"another name in the same repository", []string{"race:1"}, tag},
		{"a container for an image with two names", []string{"race:1", "race:2"}, use},
	} {
		for wait := range 7 {
			lab.race(test.name, test.names, test.change, wait)
		}
	}
}

// race lets something happen to an image before a certain request of its removal.
func (l *lab) race(what string, names []string, change func(id string), wait int) {
	l.t.Helper()

	id := l.untagged(fmt.Sprintf("FROM %s\nRUN echo '%s %d' > /which\n", l.base, what, wait))
	for _, name := range names {
		l.docker("tag", id, name)
	}

	inTime := false
	address, changed := l.between(wait, func() {
		if inTime = l.exists("image", id); inTime {
			change(id)
		}
	})

	_, stderr, code := l.runAt(address, cleanCommand, yesOption, "--image-age", "0", imageOption, id)
	l.t.Logf("%s, before request %d: in time %v, exit code %d, %s", what, wait, inTime, code, strings.TrimSpace(stderr))

	if left := l.docker("images", "--all", "--format", "{{.Repository}}"); strings.Contains(left, "layerdust") {
		l.t.Errorf("%s, before request %d: a name of ours stays:\n%s", what, wait, left)
	}

	if changed() && inTime {
		if code != 1 || !l.exists("image", id) {
			l.t.Errorf("%s, before request %d: the image is gone", what, wait)
		}

		if l.exists("container", "user") {
			l.keeps("image", names...)
		}
	}

	l.forget("rm", "user")
	l.forget("rmi", "race:1", "race:2", "race:kept")
	l.ask(cleanCommand, yesOption, "--image-age", "0")
}

// forget removes things that may be there.
func (l *lab) forget(command string, names ...string) {
	for _, name := range names {
		//nolint:errcheck // see above
		_, _ = l.try(command, name)
	}
}

func TestDaemonLeavesARunningBuildAlone(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	built := make(chan error, 1)
	folder := t.TempDir()

	content := "FROM " + lab.base + "\nRUN " + file("first", 3) + "\nRUN --mount=type=cache,target=/c touch /c/x; sleep 15\nRUN ls /first\n"
	if err := os.WriteFile(filepath.Join(folder, "Dockerfile"), []byte(content), 0o600); err != nil {
		t.Fatalf("write a Dockerfile: %v", err)
	}

	go func() {
		output, err := lab.try(buildCommand, quietOption, "--tag", "busy", folder)
		if err != nil {
			err = fmt.Errorf("%w: %s", err, output)
		}

		built <- err
	}()

	for range 60 {
		if strings.Contains(lab.docker("system", "df", "--verbose"), "exec.cachemount") {
			break
		}

		time.Sleep(200 * time.Millisecond)
	}

	lab.ask(cleanCommand, yesOption, "--cache", "--cache-age", "0")

	if err := <-built; err != nil {
		t.Errorf("the build failed: %v", err)
	}
}

func TestDaemonFreesTheStepsOfTheClassicBuilder(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	folder := t.TempDir()

	content := "FROM " + lab.base + "\nRUN " + file("one", 5) + "\nENV A=1\nRUN " + file("two", 7) + "\n"
	if err := os.WriteFile(filepath.Join(folder, "Dockerfile"), []byte(content), 0o600); err != nil {
		t.Fatalf("write a Dockerfile: %v", err)
	}

	//nolint:gosec // the address is that of the daemon for tests
	command := exec.CommandContext(t.Context(), "docker", hostOption, lab.address, buildCommand, "--tag", "classic", folder)
	command.Env = append(lab.environment(), "DOCKER_BUILDKIT=0")

	if output, err := command.CombinedOutput(); err != nil {
		t.Skipf("no classic builder: %v\n%s", err, output)
	}

	lab.cleaned("an image of the classic builder", imageOption, "classic")

	if left := lab.docker("images", "--all", quietOption); strings.Contains(left, "\n") {
		t.Errorf("steps are left:\n%s", lab.docker("images", "--all"))
	}
}

func TestDaemonCountsLogsAsTheyAreStored(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	script := "i=0; while [ $i -lt 20000 ]; do echo \"line $i <&> \\\"q\\\" $(printf '\\t')\"; echo e$i >&2; i=$((i+1)); done; printf end"

	for name, options := range map[string][]string{
		"json-file": nil, "json-file on a terminal": {"--tty"}, "rotated": {"--log-opt", "max-size=300k", "--log-opt", "max-file=3"},
		localName: {"--log-driver", localName}, "none": {"--log-driver", "none"},
	} {
		id := lab.docker(append(append([]string{"create"}, options...), lab.base, "sh", "-c", script)...)
		lab.docker("start", id)
		lab.docker("wait", id)

		stored := lab.disk("cat $(find /disk/containers/" + id + " -name '*json.log*' -o -name 'container.log*') < /dev/null | wc -c")

		size, err := strconv.ParseInt(stored, 10, 64)
		if err != nil {
			t.Fatalf("size of the log: %v", err)
		}

		entry := lab.entry(id)
		t.Logf("%-24s stored %8d, counted %8d", name, size, entry.LogSize)

		if off := entry.LogSize - size; max(off, -off) > size/100+100 {
			t.Errorf("%s: stored %d, counted %d", name, size, entry.LogSize)
		}
	}
}

func TestDaemonCountsEachPlatform(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	if !strings.Contains(lab.docker("info", "--format", "{{.DriverStatus}}"), "containerd.snapshotter") {
		t.Skip("one platform per image")
	}

	before := lab.ask().Sizes["total"]

	for _, platform := range []string{"linux/amd64", "linux/arm64", "linux/s390x"} {
		lab.docker("pull", quietOption, "--platform", platform, lab.base)
	}

	if after := lab.ask(); strings.Contains(strings.Join(after.Unmeasured, " "), "other platforms") {
		t.Skip("the daemon does not tell, and that is said")
	}

	if grown := lab.ask().Sizes["total"] - before; grown < 5_000_000 {
		t.Errorf("two more platforms take %d", grown)
	}

	lab.agrees(5, 5)
}

func TestDaemonAsksTheRegistry(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	registry := lab.pull("registry:2")
	lab.docker("run", "--detach", "--name", "registry", "--publish", "127.0.0.1:5000:5000", "--env", "REGISTRY_STORAGE_DELETE_ENABLED=true",
		registry)

	for _, name := range []string{"there", goneName, localName} {
		lab.image("localhost:5000/"+name+":1", "FROM "+lab.base+"\nRUN "+file(name, 2)+"\n")
	}

	lab.push("localhost:5000/there:1")
	lab.push("localhost:5000/gone:1")

	// An image that was built here counts as such, also when it was pushed. So each comes back from the registry.
	lab.docker("rmi", "localhost:5000/there:1", "localhost:5000/gone:1")
	lab.docker("builder", "prune", "--all", "--force")
	lab.docker("pull", quietOption, "localhost:5000/there:1")
	lab.docker("pull", quietOption, "localhost:5000/gone:1")
	lab.docker("exec", "registry", "rm", "-rf", "/var/lib/registry/docker/registry/v2/repositories/gone")

	for name, want := range map[string]bool{"there": true, goneName: false, localName: false} {
		for _, one := range lab.ask("list", "images", "--ask-registry").Items {
			if one.Name == "localhost:5000/"+name+":1" && (one.Pullable == nil || *one.Pullable != want) {
				t.Errorf("%s: pullable = %v, want %v", name, one.Pullable, want)
			}
		}
	}

	lab.ask(cleanCommand, "--pullable", yesOption)

	lab.keeps("image", "localhost:5000/gone:1", "localhost:5000/local:1")

	if lab.exists("image", "localhost:5000/there:1") {
		t.Error("the image that can be pulled again is still there")
	}
}

// push waits for the registry to start.
func (l *lab) push(name string) {
	l.t.Helper()

	for range 30 {
		if _, err := l.try("push", quietOption, name); err == nil {
			return
		}

		time.Sleep(time.Second)
	}

	l.docker("push", name)
}

func TestDaemonSaysWhatAContainerOfAGoneImageHolds(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	lab.image("moving", "FROM "+lab.base+"\nRUN "+file("old", 9)+"\n")
	lab.docker("run", "--name", "holder", "moving", "true")
	lab.image("moving", "FROM "+lab.base+"\nRUN "+file("new", 1)+"\n")
	lab.docker("builder", "prune", "--all", "--force")
	lab.cleaned("a container whose image lost its name", "--container", "holder")
}
