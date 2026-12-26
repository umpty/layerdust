package app_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/umpty/layerdust/internal/fake"
)

func TestPromisesNothingForTheLengthOfFiles(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.check("up to 3.0 MB containers 2\nup to 240 MB volumes 3\nup to 526 MB together\nup to 140 MB blog down\n"+
		"100 MB shared by projects", "")
	session.check(`"up_to":["containers","volumes","total"]`, "", "--json")
	session.check("<80.0 MB <80.0 MB volume blog_data", "", "list")
	session.check("size up to 80.0 MB\nfrees up to 80.0 MB", "", "why", "blog_data")
	session.check(`"size":80000000,"up_to":true,"frees_at_least":0,"frees_at_most":80000000`, "", "why", "blog_data", "--json")
	session.check("up to 80.0 MB volume its data is lost for good blog_data\nTogether: up to 80.0 MB\n"+
		"Came free on the disk of the daemon: up to 80.0 MB", "", "clean", "--yes", "--volume", "blog_data")

	// The store of containerd measures the layer of a container, and not the length of its files.
	session = newSession(t)
	session.fake.Containerd = true
	session.check("3.0 MB containers 2\nup to 240 MB volumes 3", "")
	session.check("Together: 1.0 MB", "", "clean", "--dry-run", "--container", "shop-job-1")
}

func TestShowsNoEscapeCodeFromARegistry(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.fake.Busy = true
	session.fake.Says = "toomanyrequests: slow \x1b[2J\u202edown"

	_, stderr, err := session.run(t.Context(), "clean", "--pullable", "--yes")
	if err == nil || strings.ContainsAny(stderr, "\x1b\u202e") || !strings.Contains(stderr, `slow \x1b[2J\u202edown`) {
		t.Errorf("stderr = %q, %v", stderr, err)
	}
}

func TestNamesTheUnknownLayersAtTheEndToo(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	old := fake.Now().Add(-30 * 24 * time.Hour)
	session.fake.Records = []*fake.Record{
		{ID: "a", Type: regular, Description: fromLocal, LastUsedAt: &old},
		{ID: "b", Type: regular, Description: fromLocal, LastUsedAt: &old, InUse: true},
		{ID: "c", Type: regular, Description: "pulled from x", LastUsedAt: &old},
		{ID: "d", Type: regular, Description: "mount / from exec make d", LastUsedAt: &old, Size: 7_000_000},
	}
	session.check("Together: 7.0 MB and 2 layers of unknown size\n"+
		"Came free on the disk of the daemon: 7.0 MB and 2 layers of unknown size", "", "clean", "--cache", "--yes")
}

func TestPutsTheDaemonIntoTheCommandsItPrints(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	host := "--host " + session.address

	session.check("To see and remove it: layerdust clean "+host, "", "--host", session.address)
	session.check("remove layerdust clean "+host+" --image blog-app:latest", "", "why", "blog-app", "--host", session.address)
}

func TestTellsWhatSomebodyElseRemoved(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.fake.Before(func(method, path string) {
		if method == http.MethodDelete && strings.HasPrefix(path, "/volumes/") {
			session.fake.Volumes = nil
		}
	})

	stdout, stderr, err := session.run(t.Context(), "clean", "--yes", "--volume", "blog_data")
	if err != nil || !strings.Contains(stdout, "Came free on the disk of the daemon: 0 B") ||
		stderr != "layerdust: the volume blog_data was gone already\n" {
		t.Errorf("stdout = %q, stderr = %q, %v", stdout, stderr, err)
	}
}

func TestTellsWhichNamesAreMissingWhenItIsStopped(t *testing.T) {
	t.Parallel()

	session := newSession(t)
	session.fake.Images[2].Names = []string{"blog-app:1", "blog-app:2"}
	ctx, cancel := context.WithCancel(t.Context())
	broken := false

	session.fake.Before(func(method, _ string) {
		if broken {
			panic(http.ErrAbortHandler)
		}

		if len(session.fake.Images[2].Names) == 1 && method != http.MethodGet {
			broken = true

			cancel()
			panic(http.ErrAbortHandler)
		}
	})

	_, stderr, err := session.run(ctx, "clean", "--yes", "--image", "blog-app:1", "--image", "blog-app:2")
	if err == nil || !strings.Contains(stderr, "docker tag "+short("blog-image")+" blog-app:1") {
		t.Errorf("stderr = %q, %v", stderr, err)
	}
}
