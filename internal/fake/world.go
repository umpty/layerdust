package fake

import (
	"fmt"
	"strings"
	"time"
)

const (
	megabyte = 1_000_000
	day      = 24 * time.Hour
	regular  = "regular"
)

// Now is the time in an invented world.
func Now() time.Time { return time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC) }

// Hash makes a hash that a person can recognize.
func Hash(word string) string {
	digits := fmt.Sprintf("%x", word)

	return "sha256:" + digits + strings.Repeat("0", 64-len(digits)) //nolint:mnd // the length of such a hash
}

// Step makes a layer whose archive has half the size of its files.
func Step(word string, megabytes int64) Layer {
	files := megabytes * megabyte

	return Layer{Hash: Hash(word), Files: files, Archive: files >> 1, Step: "RUN make " + word}
}

// Shop is a machine of a developer: a base image, a project that runs, one that is down, and leftovers of both.
//
//nolint:mnd // the numbers are the invented world
func Shop() *Daemon {
	daemon := New()
	now := Now()
	base := Step("base", 100)
	old := now.Add(-30*day - time.Millisecond)
	compose := func(name string) map[string]string { return map[string]string{"com.docker.compose.project": name} }

	daemon.Images = []*Image{
		{
			ID: Hash("base-image"), Names: []string{"debian:13"}, Digests: []string{"debian@" + Hash("debian")},
			Layers: []Layer{base}, Settings: []string{`CMD ["bash"]`}, Created: old, Pulled: true,
		},
		{
			ID: Hash("web-image"), Names: []string{"shop-web:latest"}, Layers: []Layer{base, Step("web", 40)}, Created: old,
			Labels: compose("shop"), Built: true,
		},
		{
			ID: Hash("blog-image"), Names: []string{"blog-app:latest"}, Layers: []Layer{base, Step("blog", 60)}, Created: old,
			Labels: compose("blog"), Built: true,
		},
		{ID: Hash("lost-image"), Layers: []Layer{base, Step("lost", 25)}, Created: old, Built: true},
		{ID: Hash("fresh-image"), Layers: []Layer{base, Step("fresh", 5)}, Created: now.Add(-time.Hour - time.Millisecond), Built: true},
		{
			ID: Hash("pinned-image"), Digests: []string{"redis@" + Hash("redis")}, Layers: []Layer{Step("redis", 30)},
			Created: old, Pulled: true,
		},
	}
	daemon.Containers = []*Container{
		{
			ID: Hash("web-1")[7:], Name: "shop-web-1", Image: Hash("web-image"), State: "running", Labels: compose("shop"),
			Started: now.Add(-day), Written: 2 * megabyte, Log: []string{"ready"}, Volumes: []string{"shop_data"},
		},
		{
			ID: Hash("job-1")[7:], Name: "shop-job-1", Image: Hash("web-image"), State: "exited", Labels: compose("shop"),
			Started: now.Add(-3 * day), Finished: now.Add(-2 * day), Written: megabyte,
		},
	}
	daemon.Volumes = []*Volume{
		{Name: "shop_data", Size: 70 * megabyte, Created: old, Labels: compose("shop")},
		{Name: "blog_data", Size: 80 * megabyte, Created: old, Labels: compose("blog")},
		{Name: Hash("nameless")[7:], Size: 90 * megabyte, Created: old},
	}
	daemon.Records = []*Record{
		{ID: "root", Type: regular, Description: "from local ", Shared: true, CreatedAt: old, LastUsedAt: &old},
		{
			ID: "stale", Parents: []string{"root"}, Type: regular, Description: "mount / from exec make stale",
			Size: 12 * megabyte, CreatedAt: old, LastUsedAt: &old,
		},
		{ID: "mount", Type: "exec.cachemount", Description: "cached mount /c", Size: 8 * megabyte, CreatedAt: now, LastUsedAt: &now},
		{ID: "busy", Type: regular, Description: "mount / from exec make busy", Size: 3 * megabyte, CreatedAt: old, InUse: true},
	}
	daemon.Registry = map[string]string{
		"debian:13": Hash("debian"), "redis@" + Hash("redis"): Hash("redis"),
	}

	return daemon
}
