package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/umpty/layerdust/internal/app"
	"github.com/umpty/layerdust/internal/command"
	"github.com/umpty/layerdust/internal/engine"
	"github.com/umpty/layerdust/internal/fake"
)

const (
	regular   = "regular"
	fromLocal = "from local "
)

// session is the program next to a daemon in memory.
type session struct {
	t       *testing.T
	fake    *fake.Daemon
	address string
	input   string
	watched bool
	clock   func() time.Time
}

func newSession(t *testing.T) *session {
	t.Helper()

	world := fake.Shop()

	return &session{t: t, fake: world, address: world.Start(t), clock: fake.Now}
}

func (s *session) run(ctx context.Context, arguments ...string) (stdout, stderr string, err error) {
	s.t.Helper()

	input, err := command.Parse(arguments)
	if err != nil {
		s.t.Fatalf("parse %q: %v", arguments, err)
	}

	var out, faults strings.Builder

	err = app.Run(ctx, input, &app.Surroundings{
		Settings: engine.Settings{Variable: func(name string) string {
			return map[string]string{"DOCKER_HOST": s.address}[name]
		}},
		Input: strings.NewReader(s.input), Output: &out, Errors: &faults, Asks: s.input != "", Watched: s.watched, Now: s.clock,
	})
	s.fake.Settle()

	if err != nil {
		faults.WriteString("layerdust: " + err.Error() + "\n")
	}

	return out.String(), faults.String(), err
}

// check runs the program and looks for each line of stdout, and for stderr. No stderr means success.
func (s *session) check(stdout, stderr string, arguments ...string) {
	s.t.Helper()

	gotOut, gotErr, err := s.run(s.t.Context(), arguments...)
	if (err != nil) != (stderr != "") {
		s.t.Errorf("%q: %v", arguments, err)
	}

	for line := range strings.SplitSeq(stdout, "\n") {
		if !strings.Contains(squeeze(gotOut), line) || stdout == "" && gotOut != "" {
			s.t.Errorf("%q: stdout lacks %q:\n%s", arguments, line, gotOut)
		}
	}

	if !strings.Contains(gotErr, stderr) || stderr == "" && gotErr != "" {
		s.t.Errorf("%q: stderr = %q, want %q", arguments, gotErr, stderr)
	}
}

// squeeze makes one space out of many, so that a column can change its width.
func squeeze(text string) string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		lines[index] = strings.Join(strings.Fields(line), " ")
	}

	return strings.Join(lines, "\n")
}

func TestShowsWhatTakesTheSpace(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.check(`Docker 29.0.0, overlay2, tcp://127.0.0.1:
260 MB images 6
3.0 MB containers 2
240 MB volumes 3
23.0 MB build cache 4
526 MB together
140 MB blog down
113 MB shop running
100 MB shared by projects
150 MB no project
Certainly not needed: 37.0 MB. To see and remove it: layerdust clean`, "")

	session.check(`<80.0 MB <80.0 MB volume blog_data blog unknown by name no container, its project is down, may hold data
60.0 MB 160 MB image blog-app:latest blog unknown by name no container, built here for blog
0 B 100 MB image debian:13 - unknown by name no container, known to a registry
12.0 MB 12.0 MB cache build steps - 30 days ago not needed not used since`, "", "list")
	session.check("image shop-web:latest", "", "list", "images")
	session.check("container shop-job-1", "", "list", "containers")
	session.check("debian:13 - unknown by name no container, known to a registry, can be pulled again", "",
		"list", "images", "--ask-registry")

	if stdout, _, err := session.run(t.Context(), "list", "volumes"); err != nil || strings.Contains(stdout, "image") {
		t.Errorf("the list of volumes has images:\n%s", stdout)
	}
}

func TestExplainsOneThing(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.check(`image blog-app:latest
size 160 MB
shares with `+short("fresh-image")+", "+short("lost-image")+`, debian:13, shop-web:latest
build cache may hold layers of it too
frees 60.0 MB
project blog
verdict by name: no container, built here for blog
remove layerdust clean --image blog-app:latest`, "", "why", "blog-app")
	session.check(`container shop-job-1
own layer up to 1.0 MB
image as it was named
verdict by name: stopped
remove layerdust clean --container `+short("job-1"), "", "why", "shop-job-1")
	session.check("volume shop_data\nverdict in use: mounted by shop-web-1", "", "why", "shop_data")
	session.check("verdict not needed: no name, no container, nothing is made from it\nremove layerdust clean", "",
		"why", short("lost-image"))
	session.check(`"pullable":true`, "", "why", "debian:13", "--ask-registry", "--json")
	session.check("", `there is no image, container or volume a\x1bb`, "why", "a\x1bb")
}

func short(word string) string { return fake.Hash(word)[7:19] }

func TestShowsAPlanAndRemovesNothing(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.check("25.0 MB image no name, no container, nothing is made from it "+short("lost-image")+"\n"+
		"12.0 MB cache not used since 2026-05-13 1 piece\nTogether: 37.0 MB", "", "clean", "--dry-run")
	session.check(`"frees_at_least":37000000`, "", "clean", "--dry-run", "--json")
	session.check("Together: 37.0 MB", "", "clean", "--dry-run", "--quiet")
	session.check("", "the image shop-web:latest cannot go", "clean", "--dry-run", "--image", "shop-web")

	if changes := session.fake.Changes(); len(changes) > 0 {
		t.Errorf("a dry run changed something: %q", changes)
	}
}

func TestRemovesWithoutAsking(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.check("Together: 37.0 MB\nCame free on the disk of the daemon: 37.0 MB", "", "clean", "--yes")
	session.check("Nothing to remove.", "", "clean", "--yes")
	session.check("", "", "clean", "--yes", "--quiet", "--volume", "blog_data")
	session.check(`"removed":true`, "", "clean", "--yes", "--json", "--image", "blog-app")

	if images, _, volumes := session.fake.Left(); images != 4 || volumes != 2 {
		t.Errorf("%d images and %d volumes are left", images, volumes)
	}
}

func TestRemovesWhatTheRegistryHas(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.check("debian:13\nredis@", "", "clean", "--pullable", "--yes")

	if images, _, _ := session.fake.Left(); images != 4 {
		t.Errorf("%d images are left", images)
	}

	session.check("Nothing to remove.", "", "clean", "--pullable", "--yes")
}

func TestSaysWhatStayed(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	use := func(image string) {
		session.fake.Before(func(method, _ string) {
			if method != http.MethodGet {
				session.fake.Containers = append(session.fake.Containers, &fake.Container{ID: "new", Image: fake.Hash(image)})
			}
		})
	}
	use("lost-image")

	session.check("", "layerdust: the image "+short("lost-image")+" stays: ", "clean", "--yes", "--quiet")
	use("blog-image")
	session.check(`"kept":"remove the image`, "not everything is gone", "clean", "--yes", "--json", "--image", "blog-app")
}

func TestAsksBeforeItRemoves(t *testing.T) {
	t.Parallel()

	for answer, removed := range map[string]bool{"y\n": true, "YES\n": true, "n\n": false, "\n": false, "yes": false, "sure\n": false} {
		session := newSession(t)
		session.input = answer

		stdout, stderr, err := session.run(t.Context(), "clean")
		if images, _, _ := session.fake.Left(); (images == 5) != removed || (err == nil) != removed {
			t.Errorf("%q: %d images are left, %v\n%s", answer, images, err, stdout)
		}

		if !strings.Contains(stderr, "Together: 37.0 MB\n\nRemove? [y/N] ") {
			t.Errorf("%q: stderr = %q", answer, stderr)
		}
	}
}

func TestRefusesWhenNobodyCanAnswer(t *testing.T) {
	t.Parallel()

	if _, _, err := newSession(t).run(t.Context(), "clean"); !errors.Is(err, app.ErrNobody) {
		t.Errorf("err = %v", err)
	}
}

func TestStopsWhileItAsks(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	ctx, cancel := context.WithCancel(t.Context())
	reader, writer := io.Pipe()

	defer writer.Close() //nolint:errcheck // nobody reads it any more

	input, err := command.Parse([]string{"clean"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	err = app.Run(ctx, input, &app.Surroundings{
		Settings: engine.Settings{Host: session.address, Variable: func(string) string { return session.address }},
		Input:    reader, Output: io.Discard, Errors: stopAt{"Remove?", cancel}, Asks: true, Now: fake.Now,
	})
	if images, _, _ := session.fake.Left(); err == nil || images != 6 {
		t.Errorf("err = %v, %d images", err, images)
	}
}

// stopAt calls something when a text is written.
type stopAt struct {
	text string
	call func()
}

func (s stopAt) Write(text []byte) (int, error) {
	if strings.Contains(string(text), s.text) {
		s.call()
	}

	return len(text), nil
}

func TestTellsWhatIsGoneWhenItIsStopped(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	ctx, cancel := context.WithCancel(t.Context())

	session.fake.Before(func(method, path string) {
		if method == http.MethodDelete && strings.Contains(path, "containers") {
			cancel()
		}
	})

	stdout, _, err := session.run(ctx, "clean", "--yes", "--container", "shop-job-1", "--volume", "blog_data")
	if _, _, volumes := session.fake.Left(); err == nil || volumes != 3 || !strings.Contains(stdout, "Came free") {
		t.Errorf("err = %v, %d volumes\n%s", err, volumes, stdout)
	}
}

func TestShowsProgressOnATerminalOnly(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	passed := time.Duration(0)
	session.clock = func() time.Time {
		passed += time.Second

		return fake.Now().Add(passed)
	}

	if _, stderr, err := session.run(t.Context(), "list"); err != nil || stderr != "" {
		t.Errorf("stderr = %q, %v", stderr, err)
	}

	session.watched = true

	_, stderr, err := session.run(t.Context(), "list")
	if err != nil || !strings.Contains(stderr, "reading disk usage") || !strings.Contains(stderr, "reading images 6 of 6") ||
		!strings.HasSuffix(stderr, "\r\x1b[K") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestSaysWhenTheRegistryRefusesToAnswer(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.fake.Busy = true
	session.check("", "can the image be pulled again: ", "clean", "--pullable", "--yes")
	session.check("", "toomanyrequests", "list", "--ask-registry")

	if images, _, _ := session.fake.Left(); images != 6 {
		t.Errorf("%d images are left", images)
	}
}

func TestFailsWhenTheDaemonFails(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"/info", "/system/df", "/images/json", "/images/" + fake.Hash("blog-image") + "/json",
		"/images/" + fake.Hash("blog-image") + "/history", "/containers/" + fake.Hash("job-1")[7:] + "/json", "/plugins",
	} {
		session := newSession(t)
		session.fake.Broken = path
		session.check("", "out of order", "list")
	}
}

func TestLeavesOutWhatDisappearsWhileItReads(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.fake.Before(func(_, path string) {
		if strings.HasPrefix(path, "/images/sha256") {
			session.fake.Images = nil
		}

		if strings.HasPrefix(path, "/containers/6") {
			session.fake.Containers = nil
		}
	})
	session.check("volume blog_data", "", "list")
}

func TestTellsDeceivingNames(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.fake.Containers[1].Name = "a\nb"
	session.fake.Volumes[1].Labels = map[string]string{"com.docker.compose.project": "\x1b[2Jevil\u202e"}

	stdout, _, err := session.run(t.Context(), "list")
	if err != nil || strings.ContainsAny(stdout, "\x1b\u202e") || !strings.Contains(stdout, `a\nb`) || !strings.Contains(stdout, `evil\u202e`) {
		t.Errorf("stdout = %q, %v", stdout, err)
	}

	stdout, _, err = session.run(t.Context())
	if err != nil || strings.ContainsAny(stdout, "\x1b\u202e") {
		t.Errorf("stdout = %q, %v", stdout, err)
	}
}

func TestShowsNoSecretFromTheBuildCache(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	for _, record := range session.fake.Records {
		record.Description = "mount / from exec /bin/sh -c login --password hunter2"
	}

	for _, image := range session.fake.Images {
		image.Settings = append(image.Settings, "ENV PASSWORD=hunter2")
	}

	for _, arguments := range []string{"", "list", "list --json", "why blog-app", "why shop-web --json", "clean --dry-run", "clean --yes --json"} {
		stdout, stderr, err := session.run(t.Context(), strings.Fields(arguments)...)
		if err != nil || strings.Contains(stdout+stderr, "hunter2") {
			t.Errorf("%q shows a password, or %v", arguments, err)
		}
	}
}

func TestSaysThatALongLogTakesMore(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.fake.Containers[1].Log = []string{strings.Repeat("a", 3000), strings.Repeat("b", 3000)}
	session.check(">3.1 kB <1.0 MB container shop-job-1", "", "list", "--log-limit", "4K")
	session.check("more than 3.1 kB container stopped 2 days ago, what it wrote is lost for good shop-job-1\nTogether: more than 3.1 kB", "", "clean", "--dry-run", "--container",
		"shop-job-1", "--log-limit", "4K")
	session.check(`"log_partial":true`, "", "why", "shop-job-1", "--json", "--log-limit", "4K")
	session.check("log more than 3.1 kB, json-file without a limit", "", "why", "shop-job-1", "--log-limit", "4K")
}

func TestTellsHowToTakeTheBuildCacheAlong(t *testing.T) {
	t.Parallel()

	const root = "root"

	const note = "Build cache that stays holds layers of these images too. To take it along: "

	session := newSession(t)
	used := fake.Now().Add(-time.Hour)
	session.fake.Records = []*fake.Record{
		{ID: root, Type: regular, Description: fromLocal, Shared: true, LastUsedAt: &used},
		{
			ID: "lost", Parents: []string{root}, Type: regular, Description: "mount / from exec make lost", Shared: true,
			Size: 25_000_000, LastUsedAt: &used,
		},
		{
			ID: "blog", Parents: []string{root}, Type: regular, Description: "mount / from exec make blog", Shared: true,
			Size: 60_000_000, LastUsedAt: &used,
		},
	}

	session.check(note+"--cache-age 0", "", "clean", "--dry-run")
	session.check("Together: 25.0 MB", "", "clean", "--dry-run", "--cache-age", "0s")
	session.check(note+"--cache --cache-age 0", "", "clean", "--dry-run", "--image", "blog-app")
}

func TestAsksAgainWhenSomethingDisappearedMeanwhile(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/system/df", "/images/json"} {
		session := newSession(t)
		session.fake.Broken, session.fake.Heals = path, 2
		session.check("526 MB together", "")
	}
}

// fields collects the names of all fields in a document.
func fields(content any, found map[string]bool) {
	switch content := content.(type) {
	case map[string]any:
		for name, inner := range content {
			found[name] = true

			fields(inner, found)
		}
	case []any:
		for _, inner := range content {
			fields(inner, found)
		}
	}
}

func TestDescribesEveryFieldOfTheJSON(t *testing.T) {
	t.Parallel()

	manual, err := os.ReadFile("../../docs/json.md")
	if err != nil {
		t.Fatalf("read the manual: %v", err)
	}

	session := newSession(t)
	session.fake.Images[2].Names = append(session.fake.Images[2].Names, "blog-app:old")
	found := make(map[string]bool)

	for _, arguments := range []string{
		"--json", "list --json --ask-registry --log-limit 1K", "why shop-job-1 --json", "clean --json --dry-run",
		"clean --json --yes --image blog-app:old", "clean --json --yes",
	} {
		stdout, stderr, err := session.run(t.Context(), strings.Fields(arguments)...)
		if err != nil {
			t.Fatalf("%q: %v\n%s", arguments, err, stderr)
		}

		var content any
		if err := json.Unmarshal([]byte(stdout), &content); err != nil {
			t.Fatalf("%q: %v", arguments, err)
		}

		fields(content, found)
	}

	if len(found) < 35 {
		t.Errorf("only %d fields were seen", len(found))
	}

	for name := range found {
		if !regexp.MustCompile("[`.]" + name + "[`.\\[]").Match(manual) {
			t.Errorf("docs/json.md lacks %s", name)
		}
	}
}

func TestPrintsCommandsThatWork(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.fake.Images[2].Names = append(session.fake.Images[2].Names, "blog-app:old")
	session.fake.Volumes[1].Name = "it's odd"
	tried := 0

	for _, name := range []string{
		"debian:13", "blog-app", short("lost-image"), short("fresh-image"), "redis@" + fake.Hash("redis"), "shop-job-1", "it's odd",
		fake.Hash("nameless")[7:],
	} {
		stdout, stderr, err := session.run(t.Context(), "why", name)
		if err != nil {
			t.Fatalf("why %s: %v\n%s", name, err, stderr)
		}

		_, printed, _ := strings.Cut(stdout, "remove ")

		// A shell takes the quotes away, which here can only stand around the last word.
		words := strings.SplitN(strings.TrimSpace(printed), " ", 4)
		last := len(words) - 1
		words[last] = strings.ReplaceAll(strings.Trim(words[last], "'"), `'\''`, "'")

		stdout, stderr, err = session.run(t.Context(), append(words[1:], "--dry-run")...)
		if err != nil || strings.Contains(stdout, "Nothing to remove") {
			t.Errorf("%q: %v\n%s%s", printed, err, stdout, stderr)
		}

		tried++
	}

	if tried != 8 {
		t.Errorf("only %d commands were tried", tried)
	}
}
