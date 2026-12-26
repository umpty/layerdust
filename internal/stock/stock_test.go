package stock_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umpty/layerdust/internal/fake"
	"github.com/umpty/layerdust/internal/stock"
)

const (
	megabyte = 1_000_000
	regular  = "regular"
	root     = "root"
	workdir  = "WORKDIR /srv"
	exited   = "exited"
)

func take(t *testing.T, daemon *fake.Daemon) *stock.Stock {
	t.Helper()

	return takeWith(t, daemon, megabyte)
}

func takeWith(t *testing.T, daemon *fake.Daemon, limit int64) *stock.Stock {
	t.Helper()

	taken, err := stock.Take(t.Context(), daemon.Open(t), stock.Options{
		LogLimit: limit, Progress: func(string, int, int) {},
	})
	if err != nil {
		t.Fatalf("take stock: %v", err)
	}

	return taken
}

func images(ids ...string) map[stock.Key]bool {
	gone := make(map[stock.Key]bool)
	for _, id := range ids {
		gone[stock.Key{Kind: stock.KindImage, ID: id}] = true
	}

	return gone
}

func expect[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()

	if got != want {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func exactly(megabytes int64) stock.Range {
	return stock.Range{Low: megabytes * megabyte, High: megabytes * megabyte}
}

func TestCountsSharedLayersOnce(t *testing.T) {
	t.Parallel()

	taken := take(t, fake.Shop())

	expect(t, "images", taken.PartSize(stock.PartImages), 260*megabyte)
	expect(t, "containers", taken.PartSize(stock.PartContainers), 3*megabyte)
	expect(t, "volumes", taken.PartSize(stock.PartVolumes), 240*megabyte)
	expect(t, "build cache", taken.PartSize(stock.PartCache), 23*megabyte)
	expect(t, "logs", taken.PartSize(stock.PartLogs), int64(len(`{"log":"ready\n","stream":"stdout","time":"2026-01-02T03:04:05.123456789Z"}`)+1))
}

func TestFreesOnlyWhatNothingElseHolds(t *testing.T) {
	t.Parallel()

	taken := take(t, fake.Shop())
	all := []string{}

	for _, image := range taken.Images {
		if image.ID != fake.Hash("pinned-image") {
			all = append(all, image.ID)
		}
	}

	expect(t, "one image", taken.Freed(images(fake.Hash("blog-image"))), exactly(60))
	expect(t, "the base alone", taken.Freed(images(fake.Hash("base-image"))), exactly(0))
	expect(t, "all images, while build cache may hold the base", taken.Freed(images(all...)),
		stock.Range{Low: 130 * megabyte, High: 230 * megabyte})

	everything := images(all...)
	everything[stock.Key{Kind: stock.KindRecord, ID: root}] = true

	expect(t, "all images and that build cache", taken.Freed(everything), exactly(230))
}

func TestCountsArchivesInTheStoreOfContainerd(t *testing.T) {
	t.Parallel()

	daemon := fake.Shop()
	daemon.Containerd = true
	now := fake.Now()
	daemon.Records = []*fake.Record{
		{ID: root, Type: regular, Shared: true, Size: 50 * megabyte, LastUsedAt: &now},
		{
			ID: "web", Parents: []string{root}, Type: regular, Description: "mount / from exec make web", Shared: true,
			Size: 60 * megabyte, LastUsedAt: &now,
		},
	}
	taken := take(t, daemon)

	expect(t, "images with archives", taken.PartSize(stock.PartImages), 390*megabyte)
	expect(t, "the copy of a build", taken.PartSize(stock.PartCache), 40*megabyte)
	expect(t, "an image that is cached", taken.Freed(images(fake.Hash("web-image"))), exactly(40))
	expect(t, "an image that is not", taken.Freed(images(fake.Hash("blog-image"))), exactly(90))
}

// Older daemons add the archives of every platform to the size of an image, and do not tell.
func TestLearnsNoLayerFromAnImageWithOtherPlatforms(t *testing.T) {
	t.Parallel()

	daemon := fake.New()
	daemon.Containerd = true
	base := fake.Step("base", 10)
	daemon.Images = []*fake.Image{
		{ID: fake.Hash("base"), Names: []string{"base:1"}, Layers: []fake.Layer{base}, Foreign: 40 * megabyte},
		{ID: fake.Hash("top"), Names: []string{"top:1"}, Layers: []fake.Layer{base, fake.Step("top", 60)}},
	}
	taken := take(t, daemon)

	expect(t, "what is on top", taken.Freed(images(fake.Hash("top"))), exactly(90))
	expect(t, "together", taken.Total(), 145*megabyte)
}

func TestSaysMostWhenTwoImagesFitTheSameBuildCache(t *testing.T) {
	t.Parallel()

	daemon := fake.New()
	for _, name := range []string{"one", "two"} {
		layer := fake.Step(name, 10)
		layer.Step = "RUN make both"
		daemon.Images = append(daemon.Images, &fake.Image{ID: fake.Hash(name), Names: []string{name + ":1"}, Layers: []fake.Layer{layer}})
	}

	daemon.Records = []*fake.Record{
		{ID: "one", Type: regular, Description: "mount / from exec make both", Shared: true, Size: 10 * megabyte},
	}

	freed := take(t, daemon).Freed(images(fake.Hash("one")))
	expect(t, "freed", freed, stock.Range{Low: 0, High: 10 * megabyte})
}

func TestTellsLayersFromSettings(t *testing.T) {
	t.Parallel()

	const empty = "sha256:5f70bf18a086007016e948b04aed3b82103a36bea41755b6cddfaf10ace3c6ef"

	daemon := fake.New()
	daemon.Images = []*fake.Image{
		{ID: fake.Hash("lower"), Names: []string{"lower:1"}, Settings: []string{workdir, "ENV A=b"}, Layers: []fake.Layer{
			fake.Step("bottom", 7), {Hash: empty, Step: workdir}, {Hash: fake.Hash("nothing"), Step: "RUN true"},
		}},
		{ID: fake.Hash("upper"), Names: []string{"upper:1"}, Layers: []fake.Layer{
			fake.Step("bottom", 7),
			{Hash: empty, Step: workdir},
			{Hash: fake.Hash("nothing"), Step: "RUN true"},
			fake.Step("top", 5),
		}},
		{ID: fake.Hash("strange"), Names: []string{"strange:1"}, Layers: []fake.Layer{{Hash: fake.Hash("odd"), Step: "ENV A=b"}}},
	}
	taken := take(t, daemon)

	expect(t, "lower", taken.Freed(images(fake.Hash("lower"))), exactly(0))
	expect(t, "upper", taken.Freed(images(fake.Hash("upper"))), exactly(5))
	expect(t, "together", taken.Total(), 12*megabyte)
}

func TestNamesWhatItCannotMeasure(t *testing.T) {
	t.Parallel()

	daemon := fake.Shop()
	old := fake.Now()
	daemon.Plugins = 2
	daemon.Volumes = append(daemon.Volumes,
		&fake.Volume{Name: "remote", Size: megabyte, Options: map[string]string{"type": "cifs", "o": "password=hunter2"}},
		&fake.Volume{Name: "odd", Size: -1})
	daemon.Containers = append(daemon.Containers,
		&fake.Container{ID: fake.Hash("orphan")[7:], Name: "orphan", Image: fake.Hash("gone"), State: exited, Finished: old},
		&fake.Container{ID: fake.Hash("other")[7:], Name: "other", Image: fake.Hash("web-image"), State: exited, Driver: "journald"})
	daemon.Records = append(daemon.Records, &fake.Record{ID: "below", Type: regular, Description: "from local ", CreatedAt: old})

	text := strings.Join(take(t, daemon).Unmeasured, "\n")

	for _, want := range []string{
		"the volume remote, whose data is outside", "the volume odd, for which", "1.0 MB that the container orphan holds",
		"the log of the container other, kept by the log driver journald", "1 layer of images that are gone", "2 plugins",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("unmeasured lacks %q:\n%s", want, text)
		}
	}

	if strings.Contains(text, "hunter2") {
		t.Errorf("a password shows:\n%s", text)
	}
}

func TestStopsReadingALongLog(t *testing.T) {
	t.Parallel()

	daemon := fake.Shop()
	daemon.Containers[0].Log = slices.Repeat([]string{strings.Repeat("a", 100)}, 100)

	taken := takeWith(t, daemon, 1000)
	log := taken.FindContainers("shop-web-1")[0].Log

	if !log.Partial || log.Size < 500 || log.Size > 1500 {
		t.Errorf("log = %+v, want a part of about 1000", log)
	}

	if !strings.Contains(strings.Join(taken.Unmeasured, "\n"), "the rest of the log of the container shop-web-1") {
		t.Errorf("unmeasured = %q", taken.Unmeasured)
	}
}

func TestCountsALogAsItIsStored(t *testing.T) {
	t.Parallel()

	lines := []string{"plain", `quotes " and \ and <&>`, "tab\tand\x1b[0m", "\u00e9\u2028", "\xff"}
	want := 0

	for _, line := range lines {
		entry, err := json.Marshal(struct {
			Log    string `json:"log"`
			Stream string `json:"stream"`
			Time   string `json:"time"`
		}{line + "\n", "stdout", "2026-01-02T03:04:05.123456789Z"})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}

		want += len(entry) + 1
	}

	// The daemon writes a tab and a broken letter as a code of six bytes, and this library in two and three.
	want += 7

	daemon := fake.Shop()
	daemon.Containers[0].Log = lines

	expect(t, "log", take(t, daemon).FindContainers("shop-web-1")[0].Log.Size, int64(want))
}

func TestSurvivesNonsenseInBuildCache(t *testing.T) {
	t.Parallel()

	daemon := fake.Shop()
	daemon.Records = []*fake.Record{
		{ID: "a", Parents: []string{"b"}, Type: regular, Shared: true},
		{ID: "b", Parents: []string{"a"}, Type: regular, Shared: true, Size: -5},
		{ID: "c", Parents: []string{"nobody", "a"}, Type: regular, Shared: true, Size: 1 << 60},
		{ID: "c", Parents: []string{"c"}, Type: regular},
	}

	for index := range 200 {
		daemon.Records = append(daemon.Records, &fake.Record{
			ID: fmt.Sprintf("r%d", index), Parents: []string{fmt.Sprintf("r%d", index+1)}, Type: regular, Shared: true,
		})
	}

	if total := take(t, daemon).PartSize(stock.PartImages); total != 260*megabyte {
		t.Errorf("images = %d", total)
	}
}

func TestFindsObjects(t *testing.T) {
	t.Parallel()

	taken := take(t, fake.Shop())

	for name, want := range map[string]string{
		"debian:13": "base-image", "docker.io/library/debian:13": "base-image", "shop-web": "web-image",
		fake.Hash("lost-image"): "lost-image", fake.Hash("lost-image")[7:20]: "lost-image",
		"redis@" + fake.Hash("redis"): "pinned-image", "redis@" + fake.Hash("redis")[:19]: "pinned-image",
	} {
		found := taken.FindImages(name)
		if len(found) != 1 || found[0].ID != fake.Hash(want) {
			t.Errorf("%s: found %d images", name, len(found))
		}
	}

	expect(t, "nothing", len(taken.FindImages("")), 0)
	expect(t, "unknown", len(taken.FindImages("debian")), 0)
	expect(t, "a hash that is cut too short", len(taken.FindImages("redis@"+fake.Hash("redis")[:18])), 0)
	expect(t, "a short name of a volume", len(taken.FindVolumes(fake.Hash("nameless")[7:15])), 0)
	expect(t, "a cut name of a volume", len(taken.FindVolumes(fake.Hash("nameless")[7:27])), 1)
	expect(t, "a cut name of a named volume", len(taken.FindVolumes("shop_dat")), 0)
}

func TestCompletesNames(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]string{
		"debian": "docker.io/library/debian:latest", "docker.io/debian:13": "docker.io/library/debian:13",
		"team/app": "docker.io/team/app:latest", "localhost/app:1": "localhost/app:1",
		"example.com:5000/app": "example.com:5000/app:latest", "a@sha256:1": "docker.io/library/a@sha256:1",
	} {
		expect(t, name, stock.FullName(name), want)
	}
}

func TestKnowsWhenAContainerWasUsed(t *testing.T) {
	t.Parallel()

	now := fake.Now()
	started, finished := now.Add(-2*time.Hour), now.Add(-time.Hour)

	expect(t, "running", (&stock.Container{State: "running", Started: started}).LastUsed(now), now)
	expect(t, "paused", (&stock.Container{State: "paused", Started: started}).LastUsed(now), now)
	expect(t, exited, (&stock.Container{State: exited, Started: started, Finished: finished}).LastUsed(now), finished)
	expect(t, "killed with its daemon", (&stock.Container{State: exited, Started: started}).LastUsed(now), started)
}
