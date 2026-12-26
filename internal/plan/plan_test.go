package plan_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umpty/layerdust/internal/engine"
	"github.com/umpty/layerdust/internal/fake"
	"github.com/umpty/layerdust/internal/plan"
	"github.com/umpty/layerdust/internal/stock"
	"github.com/umpty/layerdust/internal/verdict"
)

const (
	megabyte    = 1_000_000
	day         = 24 * time.Hour
	app         = "blog-app"
	appName     = "blog-app:latest"
	oldName     = "blog-app:old"
	data        = "blog_data"
	jobName     = "shop-job-1"
	newer       = "newer"
	topName     = "top:1"
	cache       = "build cache"
	renamed     = "it got or lost a name after the plan"
	noContainer = "there is no container"
	movesFirst  = "the first name moves"
	inUse       = "a container came to use it after the plan"
)

type scene struct {
	t      *testing.T
	fake   *fake.Daemon
	daemon *engine.Daemon
}

func newScene(t *testing.T, world *fake.Daemon) *scene {
	t.Helper()

	return &scene{t: t, fake: world, daemon: world.Open(t)}
}

func (s *scene) plan(selection *plan.Selection) (*plan.Plan, error) {
	s.t.Helper()

	found, err := stock.Take(s.t.Context(), s.daemon, stock.Options{
		LogLimit: 1000, Progress: func(string, int, int) {},
	})
	if err != nil {
		s.t.Fatalf("take stock: %v", err)
	}

	rules := verdict.Rules{ImageAge: day, CacheAge: 7 * day}

	planned, err := plan.Make(found, verdict.Judge(found, rules), rules, selection)
	if err != nil {
		return nil, fmt.Errorf("plan: %w", err)
	}

	return planned, nil
}

func (s *scene) must(selection *plan.Selection) *plan.Plan {
	s.t.Helper()

	planned, err := s.plan(selection)
	if err != nil {
		s.t.Fatalf("plan: %v", err)
	}

	return planned
}

// run carries out a plan, and returns why each thing that stayed did.
func (s *scene) run(planned *plan.Plan) string {
	s.t.Helper()

	var kept []string

	err := planned.Run(s.t.Context(), s.daemon, func(result plan.Result) {
		if result.Kept != nil {
			kept = append(kept, result.Item.Title+": "+result.Kept.Error())
		}
	})
	s.fake.Settle()

	if err != nil {
		s.t.Fatalf("run: %v", err)
	}

	return strings.Join(kept, "\n")
}

func (s *scene) image(word string) *fake.Image {
	for _, image := range s.fake.Images {
		if image.ID == fake.Hash(word) {
			return image
		}
	}

	return nil
}

func titles(planned *plan.Plan) string {
	names := make([]string, 0, len(planned.Items))
	for _, item := range planned.Items {
		names = append(names, item.Title)
	}

	return strings.Join(names, " ")
}

func short(word string) string { return fake.Hash(word)[7:19] }

func TestTakesTheUnneededWithoutNames(t *testing.T) {
	t.Parallel()

	scene := newScene(t, fake.Shop())
	planned := scene.must(&plan.Selection{})

	if got := titles(planned); got != short("lost-image")+" "+cache {
		t.Errorf("plan = %q", got)
	}

	if want := (stock.Range{Low: 37 * megabyte, High: 37 * megabyte}); planned.Freed != want {
		t.Errorf("freed = %+v", planned.Freed)
	}

	if kept := scene.run(planned); kept != "" {
		t.Errorf("kept: %s", kept)
	}

	images, containers, volumes := scene.fake.Left()
	if left := fmt.Sprint(images, containers, volumes, len(scene.fake.Records)); left != "5 2 3 3" ||
		scene.image("lost-image") != nil {
		t.Errorf("left: %s", left)
	}

	for _, image := range scene.fake.Images {
		for _, name := range image.Names {
			if strings.HasPrefix(name, stock.LeftoverRepository) {
				t.Errorf("%s keeps the name %s", image.ID, name)
			}
		}
	}
}

func TestRemovesWhatIsNamed(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name      string
		selection plan.Selection
		titles    string
		megabytes int64
	}{
		{"an image", plan.Selection{Images: []string{app}}, appName, 60},
		{"an image twice", plan.Selection{Images: []string{app, fake.Hash("blog-image")}}, appName, 60},
		{"an image by its hash", plan.Selection{Images: []string{"redis@" + fake.Hash("redis")}}, "redis@" + fake.Hash("redis"), 30},
		{"a container", plan.Selection{Containers: []string{jobName}}, jobName, 1},
		{"a volume", plan.Selection{Volumes: []string{data}}, data, 80},
		{"what the registry has", plan.Selection{Pullable: []string{fake.Hash("base-image")}}, "debian:13", 0},
		{"the build cache only", plan.Selection{Cache: true}, cache, 12},
		{
			"a project", plan.Selection{
				Images: []string{app}, Volumes: []string{data}, Containers: []string{jobName}, Cache: true,
			}, "shop-job-1 blog-app:latest blog_data build cache", 153,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			scene := newScene(t, fake.Shop())
			planned := scene.must(&test.selection)

			if got := titles(planned); got != test.titles {
				t.Errorf("plan = %q, want %q", got, test.titles)
			}

			if planned.Freed.High != test.megabytes*megabyte {
				t.Errorf("freed = %+v, want %d MB", planned.Freed, test.megabytes)
			}

			if kept := scene.run(planned); kept != "" {
				t.Errorf("kept: %s", kept)
			}
		})
	}
}

func TestRefusesToPlanWhatIsNeeded(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		selection plan.Selection
		want      string
	}{
		{plan.Selection{Images: []string{"shop-web"}}, "the image shop-web:latest cannot go: used by shop-web-1 and shop-job-1"},
		{plan.Selection{Images: []string{"shop-web"}, Containers: []string{jobName}}, "cannot go"},
		{plan.Selection{Containers: []string{"shop-web-1"}}, "the container shop-web-1 cannot go: it is running"},
		{plan.Selection{Volumes: []string{"shop_data"}}, "the volume shop_data cannot go: it is mounted by shop-web-1"},
		{plan.Selection{Volumes: []string{"shop"}}, "there is no volume shop"},
		{plan.Selection{Images: []string{"a\x1bb"}}, `there is no image a\x1bb`},
		{plan.Selection{Images: []string{fake.Hash("blog-image")[7:18]}}, "there is no image"},
		{plan.Selection{Containers: []string{fake.Hash("job-1")[7:18]}}, noContainer},
		{plan.Selection{Containers: []string{""}}, noContainer},
		{plan.Selection{Containers: []string{"nobody"}}, noContainer},
	} {
		_, err := newScene(t, fake.Shop()).plan(&test.selection)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%+v: %v, want %s", test.selection, err, test.want)
		}
	}
}

func TestTakesOneNameAndLeavesTheImage(t *testing.T) {
	t.Parallel()

	scene := newScene(t, fake.Shop())
	scene.image("blog-image").Names = []string{appName, oldName}

	planned := scene.must(&plan.Selection{Images: []string{oldName}})
	if planned.Freed.High != 0 || planned.Items[0].OnlyName != oldName ||
		planned.Items[0].Reason != "only the name goes, the image stays as blog-app:latest" {
		t.Errorf("plan = %+v, %+v", planned.Freed, planned.Items[0])
	}

	if kept := scene.run(planned); kept != "" {
		t.Errorf("kept: %s", kept)
	}

	if names := scene.image("blog-image").Names; !slices.Equal(names, []string{appName}) {
		t.Errorf("names = %q", names)
	}
}

func TestTakesTheStepsOfTheClassicBuilderFromTheTop(t *testing.T) {
	t.Parallel()

	world := fake.Shop()
	lost := world.Images[3]
	middle := &fake.Image{ID: fake.Hash("middle"), Parent: lost.ID, Layers: append(lost.Layers, fake.Step("middle", 2)), Created: lost.Created}
	top := &fake.Image{
		ID: fake.Hash("top"), Names: []string{topName}, Parent: middle.ID, Layers: append(middle.Layers, fake.Step("top", 1)),
		Created: lost.Created,
	}
	world.Images = append(world.Images, middle, top)
	scene := newScene(t, world)

	if got, want := titles(scene.must(&plan.Selection{})), cache; got != want {
		t.Errorf("without names = %q, want %q", got, want)
	}

	planned := scene.must(&plan.Selection{Images: []string{topName}})
	if got, want := titles(planned), "top:1 "+short("middle")+" "+short("lost-image"); got != want {
		t.Errorf("named = %q, want %q", got, want)
	}

	if planned.Freed.Low != 28*megabyte {
		t.Errorf("freed = %+v", planned.Freed)
	}

	top.Names = nil

	planned = scene.must(&plan.Selection{})
	if got, want := titles(planned), short("top")+" "+short("middle")+" "+short("lost-image")+" "+cache; got != want {
		t.Errorf("without a name on top = %q, want %q", got, want)
	}
}

type change struct {
	name      string
	prepare   func(world *fake.Daemon)
	selection plan.Selection
	// happens changes the daemon, when what the plan is about is still there.
	happens func(scene *scene)
	// survives tells whether everything is there that has to be after the change.
	survives func(scene *scene) bool
	// why is what is said when the change comes before the first request.
	why string
}

func changes() []change {
	used := func(image, state string) func(*scene) {
		return func(scene *scene) {
			if scene.image(image) != nil {
				scene.fake.Containers = append(scene.fake.Containers,
					&fake.Container{ID: fake.Hash(newer), Image: fake.Hash(image), State: state})
			}
		}
	}

	return []change{
		{
			"an image gets a name",
			nil,
			plan.Selection{},
			func(scene *scene) {
				if image := scene.image("lost-image"); image != nil {
					image.Names = append(image.Names, "keep:me")
				}
			},
			func(scene *scene) bool {
				return scene.image("lost-image") != nil && slices.Contains(scene.image("lost-image").Names, "keep:me")
			}, renamed,
		},
		{
			"an image gets a container",
			nil,
			plan.Selection{},
			used("lost-image", "running"),
			func(scene *scene) bool { return scene.image("lost-image") != nil }, inUse,
		},
		{
			"a named image gets a container",
			nil,
			plan.Selection{Images: []string{app}},
			used("blog-image", "exited"),
			func(scene *scene) bool {
				return scene.image("blog-image") != nil && slices.Equal(scene.image("blog-image").Names, []string{appName})
			}, inUse,
		},
		{
			"an image with two names gets a container", twoNames,
			plan.Selection{Images: []string{fake.Hash("blog-image")}},
			used("blog-image", "exited"),
			func(scene *scene) bool {
				image := scene.image("blog-image")

				return image != nil && len(image.Names) == 2
			}, inUse,
		},
		{
			"an image in the store of containerd gets a name", func(world *fake.Daemon) {
				world.Containerd = true
				world.Images[2].Digests = []string{"blog-app@" + world.Images[2].ID}
			},
			plan.Selection{Images: []string{app}},
			func(scene *scene) {
				if image := scene.image("blog-image"); image != nil {
					image.Names = append(image.Names, oldName)
				}
			},
			func(scene *scene) bool {
				return scene.image("blog-image") != nil && slices.Contains(scene.image("blog-image").Names, oldName)
			}, renamed,
		},
	}
}

// changesOfNames build another image under a name that is about to go.
func changesOfNames() []change {
	moves := func(name string) func(*scene) {
		return func(scene *scene) {
			if image := scene.image("blog-image"); image != nil && slices.Contains(image.Names, name) {
				image.Names = slices.DeleteFunc(image.Names, func(other string) bool { return other == name })
				scene.fake.Images = append(scene.fake.Images, &fake.Image{ID: fake.Hash(newer), Names: []string{name}})
			}
		}
	}
	lives := func(scene *scene) bool { return scene.image(newer) != nil }
	containerd := func(world *fake.Daemon) { world.Containerd = true }
	both := func(world *fake.Daemon) {
		world.Containerd = true

		twoNames(world)
	}
	all := plan.Selection{Images: []string{fake.Hash("blog-image")}}

	return []change{
		{"the only name moves", nil, plan.Selection{Images: []string{app}}, moves(appName), lives, ""},
		{"the only name moves, containerd", containerd, plan.Selection{Images: []string{app}}, moves(appName), lives, ""},
		{movesFirst, twoNames, all, moves(appName), lives, ""},
		{"the last name moves", twoNames, all, moves(oldName), lives, ""},
		{"the first name moves, containerd", both, all, moves(appName), lives, ""},
		{"the last name moves, containerd", both, all, moves(oldName), lives, ""},
		{"a name moves that goes alone, containerd", both, plan.Selection{Images: []string{oldName}}, moves(oldName), lives, ""},
	}
}

func twoNames(world *fake.Daemon) { world.Images[2].Names = []string{appName, oldName} }

func changesOfOthers() []change {
	return []change{
		{
			"a container starts",
			nil,
			plan.Selection{Containers: []string{jobName}},
			func(scene *scene) {
				if len(scene.fake.Containers) > 1 {
					scene.fake.Containers[1].State = "running"
				}
			},
			func(scene *scene) bool { return len(scene.fake.Containers) == 2 }, "it was started after the plan",
		},
		{
			"a volume gets a container",
			nil,
			plan.Selection{Volumes: []string{data}},
			func(scene *scene) {
				if len(scene.fake.Volumes) == 3 {
					scene.fake.Containers = append(scene.fake.Containers, &fake.Container{ID: newer, Volumes: []string{data}})
				}
			},
			func(scene *scene) bool { return len(scene.fake.Volumes) == 3 }, "volume is in use",
		},
	}
}

// Each change comes before the first request of a removal, then before the second, and so on.
func TestLeavesWhatComesIntoUseAfterThePlan(t *testing.T) {
	t.Parallel()

	const most = 12

	for _, change := range slices.Concat(changes(), changesOfNames(), changesOfOthers()) {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()

			lost := 0

			for wait := range most {
				if change.at(t, wait) {
					lost++
				}
			}

			// One moment is left, for a name that is not the last one, in the stores that know no condition.
			if most := map[bool]int{true: 1}[change.name == movesFirst]; lost > most {
				t.Errorf("at %d moments a newer image went along", lost)
			}
		})
	}
}

// at tells whether a newer image went along.
func (c *change) at(t *testing.T, wait int) bool {
	t.Helper()

	world := fake.Shop()
	if c.prepare != nil {
		c.prepare(world)
	}

	scene := newScene(t, world)
	planned := scene.must(&c.selection)
	requests, inTime := 0, false

	scene.fake.Before(func(string, string) {
		if requests == wait {
			c.happens(scene)
			// The removal can be over already, and then there was nothing to change.
			inTime = c.survives(scene)
		}

		requests++
	})

	kept := scene.run(planned)

	if inTime && !c.survives(scene) && !strings.Contains(kept, "that image is gone") {
		t.Errorf("after %d requests: it is gone, kept = %q, requests = %q", wait, kept, scene.fake.Changes())
	}

	c.agrees(t, scene, kept)

	if wait == 0 && !strings.Contains(kept, c.why) {
		t.Errorf("kept = %q, want %q", kept, c.why)
	}

	scene.tidy(t)

	return inTime && !c.survives(scene)
}

// agrees checks that an image which was to go with all its names is gone when the program says so, and only then.
func (c *change) agrees(t *testing.T, scene *scene, kept string) {
	t.Helper()

	gone := scene.image("blog-image") == nil
	if slices.Equal(c.selection.Images, []string{fake.Hash("blog-image")}) && gone != (kept == "") {
		t.Errorf("kept = %q, and the image is gone is %v", kept, gone)
	}
}

// tidy checks that no name of ours is left on an image.
func (s *scene) tidy(t *testing.T) {
	t.Helper()

	for _, image := range s.fake.Images {
		if slices.ContainsFunc(image.Names, func(name string) bool { return strings.HasPrefix(name, stock.LeftoverRepository) }) {
			t.Errorf("our name is left on %s", image.ID)
		}
	}
}

func TestLeavesAVolumeThatChanged(t *testing.T) {
	t.Parallel()

	scene := newScene(t, fake.Shop())
	planned := scene.must(&plan.Selection{Volumes: []string{data}})
	scene.fake.Volumes[1].Size++

	if kept := scene.run(planned); !strings.Contains(kept, "it changed after the plan") || len(scene.fake.Volumes) != 3 {
		t.Errorf("kept = %q, %d volumes", kept, len(scene.fake.Volumes))
	}

	planned = scene.must(&plan.Selection{Volumes: []string{data}})
	scene.fake.Volumes[1].Created = fake.Now()

	if kept := scene.run(planned); !strings.Contains(kept, "it changed after the plan") || len(scene.fake.Volumes) != 3 {
		t.Errorf("kept = %q, %d volumes", kept, len(scene.fake.Volumes))
	}
}

func TestLeavesAContainerThatRanAgain(t *testing.T) {
	t.Parallel()

	scene := newScene(t, fake.Shop())
	planned := scene.must(&plan.Selection{Containers: []string{jobName}})
	scene.fake.Containers[1].Started = fake.Now()
	scene.fake.Containers[1].Finished = fake.Now()

	if kept := scene.run(planned); !strings.Contains(kept, "it was started after the plan") || len(scene.fake.Containers) != 2 {
		t.Errorf("kept = %q", kept)
	}
}

func TestLeavesBuildCacheThatWasUsedAgain(t *testing.T) {
	t.Parallel()

	scene := newScene(t, fake.Shop())
	planned := scene.must(&plan.Selection{Cache: true})
	now := fake.Now()
	scene.fake.Records[1].LastUsedAt = &now

	if kept := scene.run(planned); !strings.Contains(kept, "1 of its 1 piece came into use after the plan") {
		t.Errorf("kept = %q", kept)
	}
}

func TestTakesWhatIsGoneAlreadyForRemoved(t *testing.T) {
	t.Parallel()

	scene := newScene(t, fake.Shop())
	planned := scene.must(&plan.Selection{
		Images: []string{app}, Volumes: []string{data}, Containers: []string{jobName}, Cache: true,
	})
	scene.fake.Images, scene.fake.Volumes, scene.fake.Containers, scene.fake.Records = nil, nil, nil, nil

	if kept := scene.run(planned); kept != "" {
		t.Errorf("kept = %q", kept)
	}
}

func TestCleansUpAfterARunThatWasKilled(t *testing.T) {
	t.Parallel()

	world := fake.Shop()
	world.Images[3].Names = []string{plan.Leftover(world.Images[3].ID)}
	scene := newScene(t, world)

	if kept := scene.run(scene.must(&plan.Selection{})); kept != "" || scene.image("lost-image") != nil {
		t.Errorf("kept = %q", kept)
	}
}

func TestStopsBetweenTwoRemovals(t *testing.T) {
	t.Parallel()

	scene := newScene(t, fake.Shop())
	planned := scene.must(&plan.Selection{Images: []string{app}, Volumes: []string{data}})
	ctx, cancel := context.WithCancel(t.Context())

	err := planned.Run(ctx, scene.daemon, func(plan.Result) { cancel() })
	if err == nil || scene.image("blog-image") != nil || len(scene.fake.Volumes) != 3 {
		t.Errorf("err = %v, %d volumes", err, len(scene.fake.Volumes))
	}
}

func TestAsksTheRegistryForExactlyThisImage(t *testing.T) {
	t.Parallel()

	const (
		name   = "a:1"
		hash   = "a@sha256:1"
		digest = "sha256:1"
	)

	for _, test := range []struct {
		name     string
		image    fake.Image
		registry map[string]string
		want     plan.Answer
	}{
		{"under its name", fake.Image{Names: []string{name}, Digests: []string{hash}}, map[string]string{name: digest}, plan.Same},
		{"gone", fake.Image{Names: []string{name}, Digests: []string{hash}}, nil, plan.Nowhere},
		{
			"moved on, but there",
			fake.Image{Names: []string{name}, Digests: []string{hash}},
			map[string]string{name: "sha256:2", hash: digest},
			plan.Newer,
		},
		{
			"moved on and gone",
			fake.Image{Names: []string{name}, Digests: []string{hash}},
			map[string]string{name: "sha256:2"},
			plan.Newer,
		},
		{
			"one name is only here",
			fake.Image{Names: []string{name, "mine:1"}, Digests: []string{hash}},
			map[string]string{name: digest},
			plan.Nowhere,
		},
		{"by its hash", fake.Image{Digests: []string{hash}}, map[string]string{hash: digest}, plan.Same},
		{"made here", fake.Image{Names: []string{name}}, map[string]string{name: digest}, plan.Here},
		{
			"made here, so nobody is asked",
			fake.Image{Names: []string{name}, Built: true, Digests: []string{hash}},
			map[string]string{name: digest},
			plan.Here,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			world := fake.New()
			test.image.ID = fake.Hash("x")
			world.Images = []*fake.Image{&test.image}
			world.Registry = test.registry
			scene := newScene(t, world)

			found, err := stock.Take(t.Context(), scene.daemon, stock.Options{Progress: func(string, int, int) {}})
			if err != nil {
				t.Fatalf("take stock: %v", err)
			}

			got, err := plan.AskRegistry(t.Context(), scene.daemon, found.Images[0])
			if err != nil || got != test.want {
				t.Errorf("answer = %q, %v, want %q", got, err, test.want)
			}
		})
	}
}

func TestTrustsWhatTheDaemonCounts(t *testing.T) {
	t.Parallel()

	world := fake.Shop()
	world.Claims = map[string]int{fake.Hash("lost-image"): 1, fake.Hash("blog-image"): 1, data: 1}
	scene := newScene(t, world)

	if got := titles(scene.must(&plan.Selection{})); got != cache {
		t.Errorf("plan = %q", got)
	}

	for _, selection := range []plan.Selection{{Images: []string{app}}, {Volumes: []string{data}}} {
		if _, err := scene.plan(&selection); err == nil || !strings.Contains(err.Error(), "cannot go") {
			t.Errorf("%+v: %v", selection, err)
		}
	}
}

func TestLeavesStepsThatAreMoreThanSteps(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(world *fake.Daemon, parent *fake.Image){
		"a name":  func(_ *fake.Daemon, parent *fake.Image) { parent.Names = []string{"parent:1"} },
		"a hash":  func(_ *fake.Daemon, parent *fake.Image) { parent.Digests = []string{"parent@sha256:1"} },
		"a claim": func(world *fake.Daemon, parent *fake.Image) { world.Claims = map[string]int{parent.ID: 1} },
		"another child": func(world *fake.Daemon, parent *fake.Image) {
			world.Images = append(world.Images, &fake.Image{ID: fake.Hash("child"), Names: []string{"child:1"}, Parent: parent.ID})
		},
	} {
		world := fake.Shop()
		parent := world.Images[3]
		world.Images = append(world.Images, &fake.Image{ID: fake.Hash("top"), Names: []string{topName}, Parent: parent.ID})
		change(world, parent)

		if got := titles(newScene(t, world).must(&plan.Selection{Images: []string{topName}})); got != topName {
			t.Errorf("%s: plan = %q", name, got)
		}
	}
}

func TestDoesNotBelieveADaemonThatOnlySaysYes(t *testing.T) {
	t.Parallel()

	world := fake.Shop()
	world.Deaf = true
	scene := newScene(t, world)
	kept := scene.run(scene.must(&plan.Selection{Images: []string{app}, Volumes: []string{data}, Containers: []string{jobName}}))

	if strings.Count(kept, "is still there") != 3 {
		t.Errorf("kept = %q", kept)
	}
}

func TestLeavesOneNameWhenItChanged(t *testing.T) {
	t.Parallel()

	for why, change := range map[string]func(scene *scene){
		renamed: func(scene *scene) { scene.image("blog-image").Names = []string{oldName} },
		"the name went to another image after the plan": func(scene *scene) {
			scene.image("blog-image").Names = []string{appName}
			scene.image("lost-image").Names = []string{oldName, "lost:1"}
		},
	} {
		scene := newScene(t, fake.Shop())
		scene.image("blog-image").Names = []string{appName, oldName}
		planned := scene.must(&plan.Selection{Images: []string{oldName}})
		change(scene)

		if kept := scene.run(planned); !strings.Contains(kept, why) || len(scene.fake.Images) != 6 {
			t.Errorf("kept = %q, want %q", kept, why)
		}
	}
}

func TestLeavesAContainerWithOneOtherTime(t *testing.T) {
	t.Parallel()

	for _, change := range []func(container *fake.Container){
		func(container *fake.Container) { container.Started = container.Started.Add(time.Second) },
		func(container *fake.Container) { container.Finished = container.Finished.Add(time.Second) },
	} {
		scene := newScene(t, fake.Shop())
		planned := scene.must(&plan.Selection{Containers: []string{jobName}})
		change(scene.fake.Containers[1])

		if kept := scene.run(planned); !strings.Contains(kept, "it was started after the plan") {
			t.Errorf("kept = %q", kept)
		}
	}
}

// While the user reads the plan, build cache gets older, and must not fall under the limit by that alone.
func TestDoesNotTakeBuildCacheThatGotOldMeanwhile(t *testing.T) {
	t.Parallel()

	const reading = time.Hour

	scene := newScene(t, fake.Shop())

	found, err := stock.Take(t.Context(), scene.daemon, stock.Options{LogLimit: 1000, Progress: func(string, int, int) {}})
	if err != nil {
		t.Fatalf("take stock: %v", err)
	}

	found.Began = found.Began.Add(-reading)
	rules := verdict.Rules{ImageAge: day, CacheAge: 7 * day}

	planned, err := plan.Make(found, verdict.Judge(found, rules), rules, &plan.Selection{Cache: true})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}

	// The clock of this daemon stands still, so a record of a week old is a week and an hour old for it.
	used := fake.Now().Add(-7*day - reading/2)
	scene.fake.Records = append(scene.fake.Records, &fake.Record{ID: "recent", Type: "regular", LastUsedAt: &used})
	scene.run(planned)

	if !slices.ContainsFunc(scene.fake.Records, func(record *fake.Record) bool { return record.ID == "recent" }) {
		t.Error("it is gone")
	}
}

func TestEndsARemovalThatHasBegun(t *testing.T) {
	t.Parallel()

	scene := newScene(t, fake.Shop())
	planned := scene.must(&plan.Selection{})
	ctx, cancel := context.WithCancel(t.Context())

	scene.fake.Before(func(method, _ string) {
		if method == http.MethodPost {
			cancel()
		}
	})

	err := planned.Run(ctx, scene.daemon, func(plan.Result) {})
	if err == nil || scene.image("lost-image") != nil || len(scene.fake.Records) != 4 {
		t.Errorf("err = %v, %d images, %d records", err, len(scene.fake.Images), len(scene.fake.Records))
	}
}

func TestRefusesAHashThatMeansTwo(t *testing.T) {
	t.Parallel()

	world := fake.Shop()
	world.Images[3].ID = world.Images[2].ID[:30] + strings.Repeat("a", 41)

	if _, err := newScene(t, world).plan(&plan.Selection{Images: []string{world.Images[2].ID[7:20]}}); err == nil ||
		!strings.Contains(err.Error(), "more than one image starts with") {
		t.Errorf("err = %v", err)
	}
}
