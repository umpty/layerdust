package main_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// These take minutes and gigabytes, so they run on request only: LAYERDUST_COMPARE=1.
func newComparison(t *testing.T) *lab {
	t.Helper()

	if os.Getenv("LAYERDUST_COMPARE") == "" {
		t.Skip("LAYERDUST_COMPARE is not set")
	}

	return newLab(t)
}

func (l *lab) project(name, image, content string) {
	l.t.Helper()

	label := "com.docker.compose.project=" + name
	l.image(image, content+"LABEL "+label+"\n")
}

func TestDaemonWithRealImages(t *testing.T) {
	t.Parallel()

	lab := newComparison(t)
	node, slim := lab.pull("node:22"), lab.pull("node:22-slim")
	python, postgres := lab.pull("python:3.13"), lab.pull("postgres:17")
	compose := func(name string) string { return "--label=com.docker.compose.project=" + name }

	packages := "RUN mkdir -p /app && cd /app && npm init -y > /dev/null && npm install --silent express typescript webpack eslint\n"
	lab.project("shop", "shop-web", "FROM "+node+"\n"+packages+"COPY Dockerfile /app/\n")
	lab.project("shop", "shop-worker", "FROM "+node+"\n"+packages+"ENV ROLE=worker\nRUN "+file("queue", 25)+"\n")
	lab.project("blog", "blog-app", "FROM "+python+"\nRUN pip install --quiet django pillow numpy\n")
	lab.docker("run", "--detach", "--name", "shop-web-1", compose("shop"), "shop-web", "sleep", "9000")
	lab.docker("run", "--detach", "--name", "shop-db-1", compose("shop"), "--env", "POSTGRES_PASSWORD=postgres",
		"--volume", "shop_db:/var/lib/postgresql/data", postgres)
	lab.docker("run", "--name", "talker", slim, "node", "-e",
		"for (let i = 0; i < 900000; i++) console.log('GET /products/' + i + ' 200 in 12 ms')")
	lab.docker("volume", "create", compose("blog"), "blog_uploads")
	lab.docker("run", "--rm", "--volume", "blog_uploads:/data", lab.base, "sh", "-c", file("data/photos", 180))

	for index := range 3 {
		lab.untagged(fmt.Sprintf("FROM %s\nRUN echo %d; %s\n", slim, index, file("old", 40)))
	}

	stdout, _, _ := lab.run("--image-age", "0")
	t.Logf("%s\n%s", stdout, lab.docker("system", "df"))

	stdout, _, _ = lab.run("list", "--image-age", "0")
	t.Log(stdout)

	total, disk := lab.ask().Sizes["total"], lab.used()
	t.Logf("counted %d together, the disk holds %d: %.1f percent", total, disk, 100*float64(total)/float64(disk))

	if total < disk*88/100 || total > disk*103/100 {
		t.Errorf("counted %d together, and the disk holds %d", total, disk)
	}

	lab.within(12, "clean", "--image-age", "0")
	lab.within(12, "clean", "--image", "blog-app", "--volume", "blog_uploads")
	lab.within(12, "clean", "--container", "talker")
	lab.within(12, "clean", "--image", slim)
	lab.within(12, "clean", "--cache", "--cache-age", "0")
}

// within compares a promise with what came free. Many small files take more than they say, because each takes whole
// blocks and overlay2 does not count those.
func (l *lab) within(percent int64, arguments ...string) {
	l.t.Helper()

	promised := l.ask(append(arguments, "--dry-run")...)
	before := l.used()
	done := l.ask(append(arguments, "--yes")...)
	freed := before - l.used()
	l.t.Logf("%-55s promised %d to %d and %d layers, freed %d", strings.Join(arguments, " "), promised.Low, promised.High,
		promised.Unknown, freed)

	const slack = 1_000_000

	most := promised.High + promised.High*percent/100 + slack
	if promised.Low != done.Low || freed < promised.Low-slack-promised.Low/50 || freed > most && promised.Unknown == 0 {
		l.t.Errorf("promised %d to %d, freed %d", promised.Low, promised.High, freed)
	}
}

func TestDaemonBudgets(t *testing.T) {
	t.Parallel()

	const images, runs, start, answer = 200, 9, 50 * time.Millisecond, 5 * time.Second

	lab := newComparison(t)

	for index := range images {
		lab.image(fmt.Sprintf("many:%d", index), fmt.Sprintf("FROM %s\nRUN echo %d > /number\nRUN echo more > /more\n", lab.base, index))
	}

	measure := func(what string, call func()) time.Duration {
		times := make([]time.Duration, 0, runs)

		for range runs {
			began := time.Now()

			call()

			times = append(times, time.Since(began))
		}

		slices.Sort(times)
		t.Logf("%-36s median %v, fastest %v, slowest %v", what, times[runs/2], times[0], times[runs-1])

		return times[runs/2]
	}

	if took := measure("layerdust --version", func() { lab.run("--version") }); took > start {
		t.Errorf("starting takes %v", took)
	}

	if took := measure("layerdust with 200 images", func() { lab.run() }); took > answer {
		t.Errorf("the overview takes %v", took)
	}

	measure("docker system df --verbose", func() { lab.docker("system", "df", "--verbose") })
}
