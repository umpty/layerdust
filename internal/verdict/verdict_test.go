package verdict_test

import (
	"testing"
	"time"

	"github.com/umpty/layerdust/internal/fake"
	"github.com/umpty/layerdust/internal/stock"
	"github.com/umpty/layerdust/internal/verdict"
)

const (
	day     = 24 * time.Hour
	justNow = "no name and no container, but made just now"
)

func rules() verdict.Rules { return verdict.Rules{ImageAge: day, CacheAge: 7 * day} }

func judge(t *testing.T, daemon *fake.Daemon) map[stock.Key]verdict.Judgement {
	t.Helper()

	taken, err := stock.Take(t.Context(), daemon.Open(t), stock.Options{
		LogLimit: 1000, Since: day, Progress: func(string, int, int) {},
	})
	if err != nil {
		t.Fatalf("take stock: %v", err)
	}

	return verdict.Judge(taken, rules())
}

func expect(t *testing.T, found map[stock.Key]verdict.Judgement, kind stock.Kind, id string, want verdict.Verdict, why string) {
	t.Helper()

	if got := found[stock.Key{Kind: kind, ID: id}]; got.Verdict != want || got.Reason != why {
		t.Errorf("%s %s: %s, %q, want %s, %q", kind, id, got.Verdict, got.Reason, want, why)
	}
}

func TestTakesOnlyWhatIsCertainlyNotNeeded(t *testing.T) {
	t.Parallel()

	found := judge(t, fake.Shop())
	image, container, volume, record := stock.KindImage, stock.KindContainer, stock.KindVolume, stock.KindRecord

	expect(t, found, image, fake.Hash("base-image"), verdict.ByName, "no container, known to a registry")
	expect(t, found, image, fake.Hash("web-image"), verdict.InUse, "used by shop-web-1 and shop-job-1")
	expect(t, found, image, fake.Hash("blog-image"), verdict.ByName, "no container, built here for blog")
	expect(t, found, image, fake.Hash("lost-image"), verdict.Unneeded, "no name, no container, nothing is made from it")
	expect(t, found, image, fake.Hash("fresh-image"), verdict.ByName, "no name and no container, but made 60 minutes ago")
	expect(t, found, image, fake.Hash("pinned-image"), verdict.ByName, "no container, pulled by its hash, which a file may ask for")
	expect(t, found, container, fake.Hash("web-1")[7:], verdict.InUse, "running")
	expect(t, found, container, fake.Hash("job-1")[7:], verdict.ByName, "stopped 2 days ago, can be started again")
	expect(t, found, volume, "shop_data", verdict.InUse, "mounted by shop-web-1")
	expect(t, found, volume, "blog_data", verdict.ByName, "no container, its project is down, may hold data")
	expect(t, found, volume, fake.Hash("nameless")[7:], verdict.ByName, "no container, anonymous, may hold data")
	expect(t, found, record, "stale", verdict.Unneeded, "not used since 2026-05-13")
	expect(t, found, record, "root", verdict.ByName, "an image has it too")
	expect(t, found, record, "mount", verdict.ByName, "used just now")
	expect(t, found, record, "busy", verdict.InUse, "a build uses it")
}

func TestKeepsAnImageOfAStoppedContainer(t *testing.T) {
	t.Parallel()

	daemon := fake.Shop()
	daemon.Containers = []*fake.Container{
		{ID: "a", Name: "a", Image: fake.Hash("lost-image"), State: "exited"},
		{ID: "b", Name: "b", Image: fake.Hash("lost-image"), State: "created"},
		{ID: "c", Name: "c", Image: fake.Hash("lost-image"), State: "dead"},
	}

	expect(t, judge(t, daemon), stock.KindImage, fake.Hash("lost-image"), verdict.InUse, "used by a and 2 others (stopped)")
	expect(t, judge(t, daemon), stock.KindContainer, "b", verdict.ByName, "never started, made unknown")
}

func TestDoesNotTrustAMadeUpDate(t *testing.T) {
	t.Parallel()

	const unknown = "no name and no container, but since when it is here is unknown"

	lately := fake.Now().Add(-time.Minute - time.Millisecond)
	old := fake.Now().Add(-90*day - time.Millisecond)

	for _, test := range []struct {
		name    string
		change  func(daemon *fake.Daemon, image *fake.Image)
		verdict verdict.Verdict
		why     string
	}{
		{"1970", func(_ *fake.Daemon, image *fake.Image) { image.Created = time.Unix(0, 0) }, verdict.ByName, unknown},
		{"before docker", func(_ *fake.Daemon, image *fake.Image) { image.Created = time.Unix(1, 5) }, verdict.ByName, unknown},
		{"a round second", func(_ *fake.Daemon, image *fake.Image) {
			image.Created = old.Truncate(time.Second)
		}, verdict.ByName, unknown},
		{"a step below it is newer", func(_ *fake.Daemon, image *fake.Image) { image.Below = lately }, verdict.ByName, unknown},
		{"a round second and a build", func(_ *fake.Daemon, image *fake.Image) {
			image.Created, image.BuiltAt = old.Truncate(time.Second), lately
		}, verdict.ByName, justNow},
		{"a round second and an old build", func(_ *fake.Daemon, image *fake.Image) {
			image.Created, image.BuiltAt = old.Truncate(time.Second), old
		}, verdict.Unneeded, "no name, no container, nothing is made from it"},
		{
			"named lately", func(_ *fake.Daemon, image *fake.Image) { image.Tagged = lately }, verdict.ByName,
			justNow,
		},
		{"loaded lately", func(daemon *fake.Daemon, image *fake.Image) {
			daemon.Events = []*fake.Event{{Action: "load", ID: image.ID, When: lately}}
		}, verdict.ByName, justNow},
		{"lost its name lately", func(daemon *fake.Daemon, image *fake.Image) {
			daemon.Events = []*fake.Event{{Action: "untag", ID: image.ID, When: lately}}
		}, verdict.Unneeded, "no name, no container, nothing is made from it"},
	} {
		daemon := fake.Shop()
		image := daemon.Images[3]
		daemon.Images = []*fake.Image{image}
		image.Created = old
		test.change(daemon, image)

		if got := judge(t, daemon)[stock.Key{Kind: stock.KindImage, ID: image.ID}]; got.Verdict != test.verdict || got.Reason != test.why {
			t.Errorf("%s: %s, %q, want %s, %q", test.name, got.Verdict, got.Reason, test.verdict, test.why)
		}
	}
}

func TestKeepsAnImageThatAContainerMounts(t *testing.T) {
	t.Parallel()

	for _, given := range []string{fake.Hash("lost-image"), fake.Hash("lost-image")[7:19]} {
		daemon := fake.Shop()
		daemon.Containers[0].Images = []string{given}
		expect(t, judge(t, daemon), stock.KindImage, fake.Hash("lost-image"), verdict.InUse, "used by shop-web-1")
	}

	daemon := fake.Shop()
	daemon.Containers[0].Images = []string{"blog-app"}
	expect(t, judge(t, daemon), stock.KindImage, fake.Hash("blog-image"), verdict.InUse, "used by shop-web-1")
}

func TestNamesTheServiceThatWantsSomething(t *testing.T) {
	t.Parallel()

	daemon := fake.Shop()
	daemon.Services = []*fake.Service{
		{Name: "idle", Image: "debian:13@" + fake.Hash("debian"), Volume: "blog_data"},
		{Name: "other", Image: "redis:7@" + fake.Hash("redis")},
	}
	found := judge(t, daemon)

	expect(t, found, stock.KindImage, fake.Hash("base-image"), verdict.ByName, "no container, but wanted by the service idle")
	expect(t, found, stock.KindImage, fake.Hash("pinned-image"), verdict.ByName, "no container, but wanted by the service other")
	expect(t, found, stock.KindVolume, "blog_data", verdict.ByName, "no container, but wanted by the service idle")
}

func TestKeepsStepsBelowANeededImage(t *testing.T) {
	t.Parallel()

	daemon := fake.Shop()
	lost := daemon.Images[3]
	daemon.Images = append(daemon.Images, &fake.Image{
		ID: fake.Hash("top"), Names: []string{"top:1"}, Parent: lost.ID, Layers: append(lost.Layers, fake.Step("top", 1)),
		Created: lost.Created,
	})

	expect(t, judge(t, daemon), stock.KindImage, lost.ID, verdict.InUse, "the image top:1 is made from it")

	daemon.Images[len(daemon.Images)-1].Names = nil
	expect(t, judge(t, daemon), stock.KindImage, lost.ID, verdict.Unneeded, "no name, no container, nothing is made from it")
}

func TestKeepsBuildCacheBelowNewerCache(t *testing.T) {
	t.Parallel()

	daemon := fake.Shop()
	now := fake.Now()
	daemon.Records = append(daemon.Records, &fake.Record{
		ID: "new", Parents: []string{"stale"}, Type: "regular", Description: "x", LastUsedAt: &now,
	})

	expect(t, judge(t, daemon), stock.KindRecord, "stale", verdict.ByName, "newer cache is made on it")
}

func TestTakesTheCopiesOfBuildsInTheStoreOfContainerd(t *testing.T) {
	t.Parallel()

	daemon := fake.Shop()
	daemon.Containerd = true
	expect(t, judge(t, daemon), stock.KindRecord, "root", verdict.Unneeded, "not used since 2026-05-13")
}

func TestShowsNamesWithoutDeceit(t *testing.T) {
	t.Parallel()

	daemon := fake.Shop()
	daemon.Containers[0].Name = "a\x1b[2K\u202eb"
	daemon.Volumes[2] = &fake.Volume{Name: "v", Driver: "other"}
	daemon.Volumes = append(daemon.Volumes, &fake.Volume{Name: "buildx_buildkit_multi0_state"})

	found := judge(t, daemon)
	expect(t, found, stock.KindVolume, "shop_data", verdict.InUse, `mounted by a\x1b[2K\u202eb`)
	expect(t, found, stock.KindVolume, "buildx_buildkit_multi0_state", verdict.ByName, "no container, the cache of another builder")
	expect(t, found, stock.KindVolume, "v", verdict.ByName, "no container, its data is elsewhere")
}

func TestDoesNotPromiseBuildCacheOfTheLastSecond(t *testing.T) {
	t.Parallel()

	daemon := fake.Shop()

	for passed, want := range map[string]verdict.Verdict{"168h": verdict.ByName, "168h0m1s": verdict.ByName, "168h0m2s": verdict.Unneeded} {
		length, err := time.ParseDuration(passed)
		if err != nil {
			t.Fatalf("parse %s: %v", passed, err)
		}

		used := fake.Now().Add(-length)
		daemon.Records[1].LastUsedAt = &used

		if got := judge(t, daemon)[stock.Key{Kind: stock.KindRecord, ID: "stale"}].Verdict; got != want {
			t.Errorf("used %s ago: %s, want %s", passed, got, want)
		}
	}
}
