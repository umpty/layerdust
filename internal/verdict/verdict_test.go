package verdict_test

import (
	"testing"
	"time"

	"github.com/umpty/layerdust/internal/fake"
	"github.com/umpty/layerdust/internal/stock"
	"github.com/umpty/layerdust/internal/verdict"
)

const day = 24 * time.Hour

func rules() verdict.Rules { return verdict.Rules{ImageAge: day, CacheAge: 7 * day} }

func judge(t *testing.T, daemon *fake.Daemon) map[stock.Key]verdict.Judgement {
	t.Helper()

	taken, err := stock.Take(t.Context(), daemon.Open(t), stock.Options{
		LogLimit: 1000, Progress: func(string, int, int) {},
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

	daemon := fake.Shop()
	daemon.Images = daemon.Images[3:4]
	daemon.Images[0].Created = time.Unix(0, 0)
	expect(t, judge(t, daemon), stock.KindImage, fake.Hash("lost-image"), verdict.ByName,
		"no name and no container, but its date is made up")

	daemon.Images[0].Created = fake.Now().Add(-90 * day)
	daemon.Images[0].Tagged = fake.Now().Add(-time.Minute)
	expect(t, judge(t, daemon), stock.KindImage, fake.Hash("lost-image"), verdict.ByName,
		"no name and no container, but made just now")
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
