package main_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	holes     = "holes"
	leftover  = "layerdust.invalid/leftover"
	movedName = "localhost:5000/moved:1"
	laterName = "localhost:5000/later:1"
)

func (l *lab) id(name string) string {
	l.t.Helper()

	return l.docker("inspect", "--type", "image", "--format", "{{.Id}}", name)
}

func (l *lab) containerd() bool {
	l.t.Helper()

	return strings.Contains(l.docker("info", "--format", "{{.DriverStatus}}"), "containerd.snapshotter")
}

// TestDaemonKeepsANewImageUnderAnOldName builds a name again in the moment before the daemon removes it.
func TestDaemonKeepsANewImageUnderAnOldName(t *testing.T) {
	t.Parallel()

	lab := newLab(t)

	for _, names := range [][]string{{"again:1"}, {"again:1", "again:2"}} {
		for _, built := range names {
			for wait := range names {
				lab.again(names, built, wait)
			}
		}
	}
}

func (l *lab) again(names []string, built string, wait int) {
	l.t.Helper()

	what := fmt.Sprintf("%s of %q before removal %d", built, names, wait)

	l.image(names[0], "FROM "+l.base+"\nRUN echo old "+what+" > /which\n")

	old := l.id(names[0])
	for _, name := range names[1:] {
		l.docker("tag", old, name)
	}

	newer := ""
	address := l.removals(func(removal int) {
		if removal == wait {
			l.image(built, "FROM "+l.base+"\nRUN echo new "+what+" > /which\n")
			newer = l.id(built)
		}
	})

	stdout, stderr, code := l.runAt(address, cleanCommand, yesOption, "--json", imageOption, old)
	l.t.Logf("%s: exit code %d, %s", what, code, strings.TrimSpace(stderr))

	done := l.read(stdout).Items[0]
	if !l.honest(done, code, old) {
		l.t.Errorf("%s: exit code %d, %+v", what, code, done)
	}

	// The older stores have no way to take the first of two names from the planned image only.
	reported := !l.containerd() && built != names[len(names)-1] && strings.Contains(done.Kept, "that image is gone")

	if !reported && (newer == "" || !l.names(built, newer)) {
		l.t.Errorf("%s: the new image or its name is gone: exit code %d, %s", what, code, stdout)
	}

	l.forget("rmi", names...)
	l.forget("rmi", old, newer)
}

// honest tells whether the answer fits an image of which a name may have moved, and that nobody else removed.
func (l *lab) honest(done *item, code int, id string) bool {
	l.t.Helper()

	if done.Removed {
		return code == 0 && !done.Already && !l.exists("image", id)
	}

	return code == 1 && done.Kept != ""
}

func (l *lab) names(name, id string) bool {
	l.t.Helper()

	return l.exists("image", name) && l.id(name) == id
}

// removals tells of each removal before the daemon gets it, counted from zero.
func (l *lab) removals(before func(removal int)) (address string) {
	l.t.Helper()

	removal := 0

	return l.proxy(func(request *http.Request) {
		if request.Method == http.MethodDelete {
			before(removal)

			removal++
		}
	})
}

// TestDaemonTellsHowToGiveANameBack loses the connection halfway and runs the command that is printed then.
func TestDaemonTellsHowToGiveANameBack(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	names := []string{"named:1", "named:2", "named:3"}

	for answers := 1; answers < len(names); answers++ {
		lab.breaks(names, answers)
	}
}

func (l *lab) breaks(names []string, answers int) {
	l.t.Helper()

	l.image(names[0], "FROM "+l.base+"\nRUN echo named > /which\n")

	id := l.id(names[0])
	for _, name := range names[1:] {
		l.docker("tag", id, name)
	}

	removals := 0

	var repaired atomic.Bool

	address := l.proxy(func(request *http.Request) {
		if request.Method == http.MethodDelete {
			removals++
		}

		if removals > answers && !repaired.Load() {
			panic(http.ErrAbortHandler)
		}
	})

	_, stderr, code := l.runAt(address, cleanCommand, yesOption, imageOption, id)
	repaired.Store(true)

	_, printed, found := strings.Cut(stderr, "which this does: ")
	if code != 1 || !found {
		l.t.Fatalf("exit code %d, %s", code, stderr)
	}

	printed, _, _ = strings.Cut(printed, "\n")
	l.t.Logf("after %d answers: %s", answers, printed)

	if output, err := l.shell("sh", "-c", printed); err != nil {
		l.t.Errorf("%s: %v\n%s", printed, err, output)
	}

	for _, name := range names {
		if !l.names(name, id) {
			l.t.Errorf("after %d answers: %s is lost", answers, name)
		}
	}

	l.docker(append([]string{"rmi"}, names...)...)
}

func TestDaemonRemovesAnImageByAllItsNames(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	lab.image("both:1", "FROM "+lab.base+"\nRUN "+file("both", 5)+"\n")
	lab.docker("tag", "both:1", "both:2")
	lab.docker("tag", "both:1", "elsewhere/both:3")
	lab.docker("builder", "prune", "--all", "--force")

	id := lab.id("both:1")

	lab.cleaned("one of three names", imageOption, "both:2")
	lab.keeps("image", "both:1", "elsewhere/both:3")
	lab.cleaned("all names that are left", imageOption, "both:1", imageOption, "elsewhere/both:3")

	if lab.exists("image", id) {
		t.Error("the image is still there")
	}
}

// create makes a container that mounts an image, for which the command of an older docker has no words.
func (l *lab) create(name, image string, command ...string) bool {
	l.t.Helper()

	words, err := json.Marshal(append([]string{"env"}, command...))
	if err != nil {
		l.t.Fatalf("write a command: %v", err)
	}

	body := fmt.Sprintf(`{"Image": %q, "Cmd": %s, "HostConfig": {"Mounts": [{"Type": "image", "Source": %q, "Target": "/mounted"}]}}`,
		l.base, words, image)

	request, err := http.NewRequestWithContext(l.t.Context(), http.MethodPost,
		"http://"+strings.TrimPrefix(l.address, "tcp://")+"/v1.48/containers/create?name="+name, bytes.NewReader([]byte(body)))
	if err != nil {
		l.t.Fatalf("ask for a container: %v", err)
	}

	request.Header.Set("Content-Type", "application/json")

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		l.t.Fatalf("ask for a container: %v", err)
	}

	text, err := io.ReadAll(response.Body)
	if err = errors.Join(err, response.Body.Close()); err != nil {
		l.t.Fatalf("read the answer: %v", err)
	}

	l.t.Logf("a container that mounts %s: %s", image, bytes.TrimSpace(text))

	return response.StatusCode == http.StatusCreated
}

func TestDaemonKeepsAnImageThatAContainerMounts(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	lab.image("mounted:1", "FROM "+lab.base+"\nRUN echo mounted > /which\n")

	if !lab.create("holder", "mounted:1") {
		t.Skip("no mounts of images")
	}

	lost := lab.untagged("FROM " + lab.base + "\nRUN echo lost > /which\n")
	// Docker 29.0 makes a file name of the whole ID, which is too long for one.
	short := strings.TrimPrefix(lost, "sha256:")[:12]
	if !lab.create("holder-of-lost", short) {
		t.Fatal("no container")
	}

	if _, stderr, code := lab.run(cleanCommand, yesOption, imageOption, "mounted:1"); code != 1 || !strings.Contains(stderr, "cannot go") {
		t.Errorf("exit code %d, %s", code, stderr)
	}

	lab.ask(cleanCommand, yesOption, "--image-age", "0", "--cache-age", "0")
	lab.keeps("image", "mounted:1", lost)

	if entry := lab.entry("mounted:1"); entry.Verdict != "in use" || entry.Reason != "used by holder (stopped)" {
		t.Errorf("%+v", entry)
	}

	lab.docker("rm", "holder-of-lost")

	address, _ := lab.between(0, func() { lab.create("late", short) })
	if _, stderr, code := lab.runAt(address, cleanCommand, yesOption, "--image-age", "0"); code != 1 || !lab.exists("image", lost) {
		t.Errorf("the image of a late container is gone: exit code %d, %s", code, stderr)
	}

	lab.lateMount()
}

// lateMount makes a container that mounts an image in the moment before the daemon removes it. The daemon does not look at
// mounts then, and the container has to work all the same.
func (l *lab) lateMount() {
	l.t.Helper()
	l.image("late:1", "FROM "+l.base+"\nRUN echo late > /which\n")

	address := l.removals(func(removal int) {
		if removal == 0 {
			l.create("reader", "late:1", "cat", "/mounted/which")
		}
	})

	_, stderr, code := l.runAt(address, cleanCommand, yesOption, imageOption, "late:1")
	l.t.Logf("a very late container: exit code %d, %s", code, stderr)

	if output := l.docker("start", "--attach", "reader"); output != "late" {
		l.t.Errorf("the container reads %q", output)
	}
}

// TestDaemonLosesTheNameOfAKilledRun leaves the name that a killed run would, on an image that is in use since.
func TestDaemonLosesTheNameOfAKilledRun(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	id := lab.untagged("FROM " + lab.base + "\nCMD [\"echo\", \"alive\"]\n")
	lab.docker("tag", id, leftover+":"+strings.TrimPrefix(id, "sha256:")[:12])
	lab.docker("create", "--name", "user", id)

	if planned := lab.ask(cleanCommand, "--dry-run"); len(planned.Items) != 0 {
		t.Errorf("%d things in the plan", len(planned.Items))
	}

	lab.ask(cleanCommand, yesOption)

	if left := lab.docker("images", "--all", "--format", "{{.Repository}}"); strings.Contains(left, "layerdust") {
		t.Errorf("our name stays:\n%s", left)
	}

	if output := lab.docker("start", "--attach", "user"); output != "alive" {
		t.Errorf("the container says %q", output)
	}
}

// TestDaemonPromisesNoMoreThanFilesTake makes files with holes, which are a thousand times longer than what they take.
func TestDaemonPromisesNoMoreThanFilesTake(t *testing.T) {
	t.Parallel()

	const gigabyte = 1 << 30

	lab := newLab(t)
	script := "truncate -s 1G data/hole; " + file("data/rows", 3)

	lab.docker("volume", "create", holes)
	lab.docker("run", "--rm", volumeOption, "holes:/data", lab.base, "sh", "-c", script)
	lab.docker("run", "--name", "holder", lab.base, "sh", "-c", "mkdir data; "+script)

	volume := lab.ask(cleanCommand, "--dry-run", volumeOption, holes)
	if volume.Low != 0 || volume.High < gigabyte {
		t.Errorf("the volume frees %d to %d", volume.Low, volume.High)
	}

	container := lab.ask(cleanCommand, "--dry-run", "--container", "holder")
	if container.Low > 4<<20 || container.High < 3<<20 {
		t.Errorf("the container frees %d to %d", container.Low, container.High)
	}

	limits := lab.ask().UpTo
	if !slices.Contains(limits, "volumes") || !slices.Contains(limits, "total") ||
		slices.Contains(limits, "containers") != (container.High >= gigabyte) {
		t.Errorf("upper limits are %q", limits)
	}

	lab.cleaned("a container with a hole", "--container", "holder")
}

func TestDaemonSaysThatASizeIsALimit(t *testing.T) {
	t.Parallel()

	lab := newLab(t)

	for want, all := range map[string][][]string{
		"up to 1.1 GB": {nil, {"why", holes}, {cleanCommand, "--dry-run", volumeOption, holes}},
		" <1.1 GB":     {{"list", "volumes"}},
		"Came free on the disk of the daemon: up to 1.1 GB": {{cleanCommand, yesOption, volumeOption, holes}},
	} {
		for _, arguments := range all {
			// The last one removes the volume, and a map has no order.
			lab.docker("volume", "create", holes)
			lab.docker("run", "--rm", volumeOption, "holes:/data", lab.base, "truncate", "-s", "1G", "/data/hole")

			if stdout, stderr, code := lab.run(arguments...); code != 0 || !strings.Contains(stdout, want) {
				t.Errorf("%q: exit code %d, want %q in %s%s", arguments, code, want, stdout, stderr)
			}
		}
	}
}

// TestDaemonDoesNotTrustADateFromABuild makes an image now that says it was made long ago.
func TestDaemonDoesNotTrustADateFromABuild(t *testing.T) {
	t.Parallel()

	lab := newLab(t)

	for _, epoch := range []string{"0", "1", "1700000000"} {
		id := lab.build([]string{buildCommand, quietOption, "--no-cache", "--build-arg", "SOURCE_DATE_EPOCH=" + epoch},
			"FROM "+lab.base+"\nRUN echo "+epoch+" > /which\n")
		created := lab.docker("inspect", "--type", "image", "--format", "{{.Created}}", id)

		done := lab.ask(cleanCommand, yesOption)
		t.Logf("%s, made %s: %d items", epoch, created, len(done.Items))

		if !lab.exists("image", id) {
			t.Errorf("the image that was just built with the date %s is gone", created)
		}
	}
}

// TestDaemonCountsWhatItRemovedItself lets a whole other run remove the same things between the plan and the removal.
func TestDaemonCountsWhatItRemovedItself(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	lab.docker("volume", "create", "both")
	lab.docker("run", "--name", "both", volumeOption, "both:/data", lab.base, "sh", "-c", file("data/rows", 3)+"; "+file("written", 2))
	lab.docker("rm", "both")
	lab.docker("run", "--name", "both", lab.base, "sh", "-c", file("written", 2))
	lab.image("both:1", "FROM "+lab.base+"\nRUN "+file("both", 4)+"\n")

	arguments := []string{
		cleanCommand, yesOption, "--json", volumeOption, "both", "--container", "both", imageOption, "both:1",
	}
	address, _ := lab.between(0, func() {
		if output, err := lab.shell(lab.binary, append([]string{hostOption, lab.address}, arguments...)...); err != nil {
			t.Errorf("the other run: %v\n%s", err, output)
		}
	})

	stdout, stderr, code := lab.runAt(address, arguments...)

	done := lab.read(stdout)
	if code != 0 || done.High != 0 || len(done.Items) < 3 {
		t.Errorf("exit code %d, %s%s", code, stdout, stderr)
	}

	for _, one := range done.Items {
		if !one.Already {
			t.Errorf("%s %s: %+v", one.Kind, one.Name, one)
		}
	}
}

// TestDaemonLeavesAnImageWhoseNameMovedOn has a registry that gives a newer image under the name of a project that is down.
func TestDaemonLeavesAnImageWhoseNameMovedOn(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	lab.docker("run", "--detach", "--name", "registry", "--publish", "127.0.0.1:5000:5000", lab.pull("registry:2"))
	lab.publish()

	for _, one := range lab.ask("list", "images", "--ask-registry").Items {
		if want, ours := map[string]bool{movedName: false, laterName: true}[one.Name]; ours && (one.Pullable == nil || *one.Pullable != want) {
			t.Errorf("%s: pullable = %v, want %v", one.Name, one.Pullable, want)
		}
	}

	if stdout, _, _ := lab.run(cleanCommand, "--pullable", "--dry-run"); !strings.Contains(stdout, laterName) {
		t.Errorf("nothing to remove:\n%s", stdout)
	}

	// The name moves in the registry between the plan and the removal, which begins with a look at the containers.
	moved := false
	address := lab.proxy(func(request *http.Request) {
		if !moved && strings.HasSuffix(request.URL.Path, "/containers/json") {
			moved = true

			lab.docker("exec", "registry", "sh", "-c",
				"cd /var/lib/registry/docker/registry/v2/repositories/later/_manifests/tags && cp 2/current/link 1/current/link")
		}
	})

	_, stderr, code := lab.runAt(address, cleanCommand, "--pullable", yesOption)
	if code != 1 || !strings.Contains(stderr, "its name gives another image now") {
		t.Errorf("exit code %d, %s", code, stderr)
	}

	lab.keeps("image", movedName, laterName)
	lab.ask(cleanCommand, "--pullable", yesOption)
	lab.keeps("image", movedName, laterName)
}

// publish leaves two older images here, of which the registry gives a newer one under the name of the first already.
func (l *lab) publish() {
	l.t.Helper()

	older := map[string]string{}

	for _, name := range []string{movedName, laterName} {
		l.image(name, "FROM "+l.base+"\nRUN echo old "+name+" > /which\n")
		l.push(name)
		older[name] = l.docker("inspect", "--type", "image", "--format", "{{index .RepoDigests 0}}", name)
	}

	next := strings.TrimSuffix(laterName, "1") + "2"
	for from, content := range map[string]string{movedName: "new moved", next: "new later"} {
		l.image(from, "FROM "+l.base+"\nRUN echo "+content+" > /which\n")
		l.push(from)
		l.docker("rmi", from)
	}

	l.forget("rmi", laterName)
	l.forget("rmi", older[movedName], older[laterName])
	l.docker("builder", "prune", "--all", "--force")

	for name, digest := range older {
		l.docker("pull", quietOption, digest)
		l.docker("tag", digest, name)
	}
}
