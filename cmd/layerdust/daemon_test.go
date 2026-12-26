package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const base = "public.ecr.aws/docker/library/alpine:3.20"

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
}

type project struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Size  int64  `json:"size"`
}

type answer struct {
	amount

	Sizes      map[string]int64 `json:"sizes"`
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
	address string
	binary  string
	home    string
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

	return lab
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
	command := exec.CommandContext(l.t.Context(), "docker", append([]string{hostOption, l.address}, arguments...)...)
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

// image builds an image from a Dockerfile, without the files that docker build prints about it.
func (l *lab) image(name, content string) {
	l.t.Helper()

	folder := l.t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "Dockerfile"), []byte(content), 0o600); err != nil {
		l.t.Fatalf("write a Dockerfile: %v", err)
	}

	l.docker("build", "--quiet", "--tag", name, folder)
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

	return out.String(), faults.String(), code
}

func (l *lab) ask(arguments ...string) answer {
	l.t.Helper()

	stdout, stderr, code := l.run(append(arguments, "--json")...)
	if code != 0 {
		l.t.Fatalf("layerdust %s: exit code %d\n%s", strings.Join(arguments, " "), code, stderr)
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

// used is what the daemon has on its disk, measured there and not by the daemon. It waits until that is stable, because
// the daemon removes files after it answers.
func (l *lab) used() int64 {
	l.t.Helper()

	const tries, stable = 20, 40_000

	last := int64(-1)

	for range tries {
		text := l.docker("run", "--rm", "--volume", "/var/lib/docker:/disk:ro", base, "du", "-xsk", "/disk")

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

	arguments = append([]string{"clean"}, arguments...)
	promised := l.ask(append(arguments, "--dry-run")...)
	before := l.used()
	done := l.ask(append(arguments, "--yes")...)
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

	if containers := l.docker("ps", "--all", "--quiet"); containers != "" {
		l.docker(append([]string{"rm", "--force", "--volumes"}, strings.Fields(containers)...)...)
	}

	l.docker("system", "prune", "--all", "--force", "--volumes")

	if volumes := l.docker("volume", "ls", "--quiet"); volumes != "" {
		l.docker(append([]string{"volume", "rm"}, strings.Fields(volumes)...)...)
	}

	l.docker("pull", "--quiet", base)
	l.used()
}

func file(name string, megabytes int) string {
	return fmt.Sprintf("dd if=/dev/urandom of=/%s bs=1M count=%d 2>/dev/null", name, megabytes)
}

func TestDaemonFreesWhatIsPromised(t *testing.T) {
	t.Parallel()

	lab := newLab(t)
	lab.empty()

	lab.image("shop-base", "FROM "+base+"\nRUN "+file("common", 30)+"\n")
	lab.image("shop-web", "FROM shop-base\nRUN "+file("web", 12)+"\nWORKDIR /srv\nENV A=1\nRUN "+file("more", 6)+"\n")
	lab.image("shop-job", "FROM shop-base\nRUN "+file("job", 17)+"\nCMD [\"true\"]\n")
	lab.image("text", "FROM "+base+"\nRUN i=0; while [ $i -lt 40 ]; do cat /bin/busybox | od -x > /t$i; i=$((i+1)); done\n")
	lab.image("other", "FROM "+base+"\nRUN --mount=type=cache,target=/c "+file("c/kept", 9)+"; "+file("other", 11)+"\n")
	lab.docker("run", "--name", "talker", "shop-web", "sh", "-c", "i=0; while [ $i -lt 40000 ]; do echo \"line $i <&> \\\"\"; i=$((i+1)); done; "+
		file("written", 8))
	lab.docker("volume", "create", "shop_data")
	lab.docker("run", "--rm", "--volume", "shop_data:/data", base, "sh", "-c", file("data/rows", 14))

	total := lab.ask().Sizes["total"]
	if disk := lab.used(); total < disk*95/100-600_000 || total > disk*102/100 {
		t.Errorf("counted %d together, and the disk holds %d", total, disk)
	} else {
		t.Logf("counted %d together, and the disk holds %d", total, disk)
	}

	lab.cleaned("an image, while the build cache stays", "--image", "other")
	lab.cleaned("a container", "--container", "talker")
	lab.cleaned("an image that shares its base", "--image", "shop-job")
	lab.cleaned("a volume", "--volume", "shop_data")
	lab.cleaned("all build cache", "--cache-age", "0")
	lab.cleaned("two images with a common base", "--image", "shop-web", "--image", "shop-base")
	lab.cleaned("an image without build cache", "--image", "text")

	lab.cleaned("the build cache of what is gone", "--cache", "--cache-age", "0")

	for _, one := range lab.ask("list").Items {
		if one.Name != base && one.High > 0 {
			t.Errorf("left: %+v", one)
		}
	}
}
