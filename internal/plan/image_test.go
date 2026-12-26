package plan_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/umpty/layerdust/internal/fake"
	"github.com/umpty/layerdust/internal/plan"
	"github.com/umpty/layerdust/internal/stock"
)

func stores() map[string]bool { return map[string]bool{"containerd": true, "overlay2": false} }

func (s *scene) busy(image string) {
	s.fake.Containers = append(s.fake.Containers, &fake.Container{ID: newer, Name: newer, Image: fake.Hash(image), State: "exited"})
}

func TestAsksTheRegistryAgainRightBeforeTheRemoval(t *testing.T) {
	t.Parallel()

	for registry, why := range map[string]string{
		fake.Hash(newer): "its name gives another image now", "": "cannot be pulled again",
	} {
		scene := newScene(t, fake.Shop())
		scene.fake.Images = scene.fake.Images[:1]
		planned := scene.must(&plan.Selection{Pullable: []string{fake.Hash("base-image")}})
		scene.fake.Registry["debian:13"] = registry

		if kept := scene.run(planned); !strings.Contains(kept, why) || len(scene.fake.Images) != 1 {
			t.Errorf("kept = %q, want %q", kept, why)
		}
	}
}

func TestLeavesANameWithTheNewerImage(t *testing.T) {
	t.Parallel()

	for store, containerd := range stores() {
		world := fake.Shop()
		world.Containerd = containerd

		twoNames(world)

		scene := newScene(t, world)
		planned := scene.must(&plan.Selection{Images: []string{fake.Hash("blog-image")}})
		changed := false

		scene.fake.Before(func(_, _ string) {
			if image := scene.image("blog-image"); !changed && !slices.Contains(image.Names, appName) {
				changed = true
				scene.fake.Images = append(scene.fake.Images, &fake.Image{ID: fake.Hash(newer), Names: []string{appName}})

				scene.busy("blog-image")
			}
		})

		kept := scene.run(planned)
		if !strings.Contains(kept, "these names belong to a newer image now, and stay there: "+appName) {
			t.Errorf("%s: kept = %q", store, kept)
		}

		if latest, older := scene.image(newer), scene.image("blog-image"); !slices.Equal(latest.Names, []string{appName}) ||
			!slices.Equal(older.Names, []string{oldName}) {
			t.Errorf("%s: newer = %q, older = %q", store, latest.Names, older.Names)
		}
	}
}

// The connection breaks after each request in turn. Whatever name is missing then has to be told, with its command.
func TestTellsHowToGiveNamesBackWhenTheConnectionDies(t *testing.T) {
	t.Parallel()

	const third, requests = "team/app:3", 10

	told := 0

	for store, containerd := range stores() {
		// The connection dies before the daemon gets a request, or before it answers.
		for last := range 2 * requests {
			world := fake.Shop()
			world.Containerd = containerd
			world.Images[2].Names = []string{appName, oldName, third}
			scene := newScene(t, world)
			planned := scene.must(&plan.Selection{Images: []string{fake.Hash("blog-image")}})
			planned.Options = " --host tcp://box:2375"
			count := 0
			dies := func(string, string) {
				count++
				if count > last/2 {
					panic(http.ErrAbortHandler)
				}
			}

			if last%2 == 0 {
				scene.fake.Before(dies)
			} else {
				scene.fake.After(dies)
			}

			kept := scene.run(planned)

			image := scene.image("blog-image")
			if image == nil {
				continue
			}

			for _, name := range []string{appName, oldName, third} {
				if slices.Contains(image.Names, name) {
					continue
				}

				told++

				if want := "docker --host tcp://box:2375 tag " + short("blog-image") + " " + name; !strings.Contains(kept, want) {
					t.Errorf("%s, after %d requests: kept = %q, want %q", store, last, kept, want)
				}
			}
		}
	}

	if told < 12 {
		t.Errorf("only %d names were missing", told)
	}
}

func TestTakesOnlyItsOwnNameFromAnImageThatStays(t *testing.T) {
	t.Parallel()

	for store, containerd := range stores() {
		for _, busy := range []bool{true, false} {
			for _, name := range []string{plan.Leftover(fake.Hash("lost-image")), plan.Leftover(fake.Hash("other-image"))} {
				world := fake.Shop()
				world.Containerd = containerd
				scene := newScene(t, world)

				// The first image in the list has no name that could protect it.
				world.Images[0].Names, world.Images[0].Digests = nil, nil

				// An earlier run was killed between two steps.
				lost := scene.image("lost-image")
				lost.Names = []string{name}

				if busy {
					scene.busy("lost-image")
				}

				planned := scene.must(&plan.Selection{Volumes: []string{data}})
				if err := planned.Tidy(t.Context(), scene.daemon, []*stock.Image{{ID: lost.ID, Leftover: name}}); err != nil {
					t.Errorf("%s: %v", store, err)
				}

				if len(lost.Names) != 0 || len(scene.fake.Images) != 6 {
					t.Errorf("%s, busy %v: names = %q, %d images", store, busy, lost.Names, len(scene.fake.Images))
				}

				scene.tidy(t)
			}
		}
	}
}

func TestTellsNoNameOfItsOwnThatAnImageNeverHad(t *testing.T) {
	t.Parallel()

	for store, containerd := range stores() {
		world := fake.Shop()
		world.Containerd = containerd
		scene := newScene(t, world)
		planned := scene.must(&plan.Selection{Images: []string{appName}})
		broken := false

		scene.fake.Before(func(method, _ string) {
			broken = broken || method == http.MethodDelete
			if broken {
				panic(http.ErrAbortHandler)
			}
		})

		if kept := scene.run(planned); kept == "" || strings.Contains(kept, stock.LeftoverRepository) {
			t.Errorf("%s: kept = %q", store, kept)
		}
	}
}

// An image without a name gets one of ours. When the connection dies, nobody knows whether it has that one still.
func TestClaimsNoNameThatNobodySaw(t *testing.T) {
	t.Parallel()

	for store, containerd := range stores() {
		for last := range 6 {
			world := fake.Shop()
			world.Containerd = containerd
			scene := newScene(t, world)
			planned := scene.must(&plan.Selection{Images: []string{fake.Hash("lost-image")}})
			count := 0

			scene.fake.Before(func(string, string) {
				count++
				if count > last {
					panic(http.ErrAbortHandler)
				}
			})

			kept := scene.run(planned)
			if strings.Contains(kept, "it keeps the name") {
				t.Errorf("%s, after %d requests: kept = %q", store, last, kept)
			}

			ours := plan.Leftover(fake.Hash("lost-image"))
			if image := scene.image("lost-image"); image != nil && slices.Contains(image.Names, ours) && !strings.Contains(kept, ours) {
				t.Errorf("%s, after %d requests: the name of ours is not told, kept = %q", store, last, kept)
			}
		}
	}
}

func TestDoesNotCallAnImageGoneThatIsThere(t *testing.T) {
	t.Parallel()

	for store, containerd := range stores() {
		world := fake.Shop()
		world.Containerd = containerd
		scene := newScene(t, world)
		planned := scene.must(&plan.Selection{Images: []string{fake.Hash("lost-image")}})

		// A second run takes its name back, which is the same one, because a container came.
		scene.fake.Before(func(method, _ string) {
			if method == http.MethodDelete {
				scene.image("lost-image").Names = nil
			}
		})

		if kept := scene.run(planned); !strings.Contains(kept, "another run was at it") || scene.image("lost-image") == nil {
			t.Errorf("%s: kept = %q", store, kept)
		}
	}
}

// The store of containerd drops an image whose only name goes to a new one.
func TestSaysThatANameMovedWhenItsImageIsGone(t *testing.T) {
	t.Parallel()

	for _, wait := range []string{http.MethodGet, http.MethodDelete} {
		for _, names := range [][]string{{appName}, {appName, oldName}} {
			world := fake.Shop()
			world.Containerd = true
			world.Images[2].Names = names
			scene := newScene(t, world)
			planned := scene.must(&plan.Selection{Images: []string{appName}})

			scene.fake.Before(func(method, _ string) {
				if method == wait && scene.image("blog-image") != nil {
					scene.fake.Images[2] = &fake.Image{ID: fake.Hash(newer), Names: names}
				}
			})

			kept := scene.run(planned)
			if !strings.Contains(kept, "the name went to another image after the plan") || scene.image(newer) == nil {
				t.Errorf("%s, %q: kept = %q", wait, names, kept)
			}
		}
	}
}

func TestSaysWhenANewNameWentAlong(t *testing.T) {
	t.Parallel()

	for store, containerd := range stores() {
		world := fake.Shop()
		world.Containerd = containerd
		scene := newScene(t, world)
		planned := scene.must(&plan.Selection{Images: []string{app}})
		image := scene.image("blog-image")

		scene.fake.Before(func(method, _ string) {
			if method == http.MethodDelete {
				image.Names = []string{"blog-app:kept"}
			}
		})

		kept := scene.run(planned)
		if gone := scene.image("blog-image") == nil; gone == containerd || gone != strings.Contains(kept, "blog-app:kept") || kept == "" {
			t.Errorf("%s: gone = %v, kept = %q", store, gone, kept)
		}
	}
}

func TestSaysWhenItsOwnNameCannotGo(t *testing.T) {
	t.Parallel()

	world := fake.Shop()
	world.Images = world.Images[3:4]
	scene := newScene(t, world)
	lost := scene.image("lost-image")
	lost.Names = []string{plan.Leftover(lost.ID)}

	images := []*stock.Image{{ID: lost.ID, Leftover: plan.Leftover(lost.ID)}}
	if err := scene.must(&plan.Selection{Images: []string{lost.ID}}).Tidy(t.Context(), scene.daemon, images); err != nil {
		t.Errorf("the image goes anyway: %v", err)
	}

	scene.busy("lost-image")

	err := scene.must(&plan.Selection{Volumes: []string{data}}).
		Tidy(t.Context(), scene.daemon, images)
	if err == nil || !strings.Contains(err.Error(), "it keeps the name "+plan.Leftover(lost.ID)) {
		t.Errorf("err = %v", err)
	}
}

func TestRemovesAnImageWhenAllItsNamesAreGiven(t *testing.T) {
	t.Parallel()

	for store, containerd := range stores() {
		world := fake.Shop()
		world.Containerd = containerd

		twoNames(world)

		scene := newScene(t, world)

		planned := scene.must(&plan.Selection{Images: []string{oldName, app}})
		if len(planned.Items) != 1 || planned.Items[0].OnlyName != "" || planned.Freed.High < 60*megabyte {
			t.Errorf("%s: %d items, %+v", store, len(planned.Items), planned.Freed)
		}

		if kept := scene.run(planned); kept != "" || scene.image("blog-image") != nil {
			t.Errorf("%s: kept = %q", store, kept)
		}
	}
}

func TestTakesTwoOfThreeNames(t *testing.T) {
	t.Parallel()

	scene := newScene(t, fake.Shop())
	scene.image("blog-image").Names = []string{appName, oldName, "blog-app:3"}

	planned := scene.must(&plan.Selection{Images: []string{appName, "blog-app:3"}})
	if kept := scene.run(planned); kept != "" || planned.Freed.High != 0 {
		t.Errorf("kept = %q, %+v", kept, planned.Freed)
	}

	if names := scene.image("blog-image").Names; !slices.Equal(names, []string{oldName}) {
		t.Errorf("names = %q", names)
	}
}

func TestLeavesAnImageThatAContainerMountsSinceThePlan(t *testing.T) {
	t.Parallel()

	scene := newScene(t, fake.Shop())
	planned := scene.must(&plan.Selection{Images: []string{app}})
	scene.fake.Containers[0].Images = []string{app}

	if kept := scene.run(planned); !strings.Contains(kept, inUse) || scene.image("blog-image") == nil {
		t.Errorf("kept = %q", kept)
	}

	if _, err := scene.plan(&plan.Selection{Images: []string{app}}); err == nil {
		t.Error("it is planned while a container mounts it")
	}
}

func TestCountsOnlyWhatItRemovedItself(t *testing.T) {
	t.Parallel()

	scene := newScene(t, fake.Shop())
	planned := scene.must(&plan.Selection{Images: []string{app}, Containers: []string{jobName}, Cache: true})
	scene.fake.Images = slices.DeleteFunc(scene.fake.Images, func(image *fake.Image) bool { return image.ID == fake.Hash("blog-image") })
	scene.fake.Records = nil

	var results []plan.Result

	if err := planned.Run(t.Context(), scene.daemon, func(result plan.Result) { results = append(results, result) }); err != nil {
		t.Fatalf("run: %v", err)
	}

	already := 0

	for _, result := range results {
		if result.Already {
			already++
		}
	}

	if freed, _ := planned.Gone(results); already != 2 || freed != (stock.Range{High: megabyte}) {
		t.Errorf("%d were gone already, freed = %+v", already, freed)
	}
}
