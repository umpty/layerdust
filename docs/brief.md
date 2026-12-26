# Brief

| Field | Value |
|---|---|
| Size | tool |
| Blueprint | [cli.md](https://github.com/umpty/handbook/blob/main/blueprints/cli.md) |
| Stack | go |
| Owner | ssl |

## Problem

A disk fills up, and Docker is the reason. `docker system df` gives four totals that do not add up to what is on the disk, and calls things reclaimable that are in use. `docker system prune` then takes the wrong things: with `-a` it removes the image of every project that is down at that moment, also when it was built here and no registry has it. So people either do not dare to clean, or lose something.

## Users

Developers and administrators who run Docker on a laptop or a server, often with Docker Compose, and who are at home in a terminal. They know what an image, a container and a volume are. They do not know which of the 200 images they still need.

## Prior art

Each tool that was used ran against a daemon of its own, Docker 29.10 with the store of containerd, on the same small machine: an image of a Compose project that is down, a stopped container with a file in it, an image pulled by its hash, an image without a name, a named volume, and an anonymous volume with data.

| Tool | Used or read | Gets right | Gets wrong | We take |
|---|---|---|---|---|
| `docker system df`, `docker system prune` | Used, on seven versions | Always there. Leaves named volumes alone | See the next section. `prune` took the stopped container with its file. With `-a --volumes` also the image of the project that is down and the anonymous volume with data. On overlay2 plain `docker image prune` takes an image that was pulled by its hash | The daemon does every removal itself, and refuses what is in use |
| docuum 0.27 | Used | Remembers when an image was last used, which Docker does not. Keeps a disk under a limit | Runs all the time. Removed the image built for the project that is down, because it was the oldest | Nothing is removed for its age alone when it cannot be made again |
| docker-sweep 0.1 | Used | Shows before it removes, knows Compose projects | Adds up shared layers more than once: it called 85 MB reclaimable on a daemon that held 63 MB | Projects in the list |
| docker-gc | Used | Exclusion lists | Archived. Its client is refused by Docker 29 | |
| dive | Used | The best look inside one image | Is about one image and removes nothing | Leaves that subject to it |
| Doku | Read, its manual | A dashboard with sizes of logs and mounts | Runs as a service, removes nothing | Logs count |

## Where docker system df and prune are wrong

Measured with `du` on the disk of the daemon, by the tests in this repository, on Docker 20.10, 24, 26, 27, 28, 29.0 and 29.10.

- **Containerd store: layers that were built here are stored three times.** The build cache keeps its own unpacked copy beside the one of the image, and both use one archive. `docker system df` of Docker 29.10 showed 347 MB on a disk that held 541 MB, and on another daemon of the same version 7.1 GB on a disk that held 6.0 GB.
- **Overlay2: base images that only the build cache still holds are counted nowhere.** After `docker rmi postgres` 300 MB stayed on the disk, `docker system df` showed 0 images and 11 MB of build cache. The daemon has no size for them, so this program says how many layers it is about. The store of containerd gives the size of their archives, and not that of their files.
- **"Reclaimable" counts shared layers of images that are in use.** With one running container on `postgres` and one small image made from it, it called 99 percent of the images reclaimable.
- **Removing an image frees nothing on overlay2 while the build cache holds its layers**, and only the unpacked half on containerd.
- **Logs are not counted at all.** By default they grow without a limit.
- **A container keeps the layers of an image that is gone from every list**, after a rebuild or `docker rmi --force`.
- **Overlay2 counts bytes, and the disk gives whole blocks.** Images with many small files take more than every number says.
- **Volumes count with the length of their files.** `docker system df` says 1.1 GB for a volume with one file of that length that is one hole and takes nothing. On overlay2 it says the same of the files that a container wrote.

## What makes this one worth using

1. Its sizes agree with the disk. What it says that comes free is compared with what does come free, on nine combinations of version and store.
2. It says for each thing why it can go or why it cannot, and which project it belongs to.
3. It takes nothing that may be needed unless it is named, and what comes into use between the plan and the removal stays.

## Stack

Go: the program is a client of an HTTP interface over sockets, TLS and ssh, which the standard library covers without a single dependency, and it ships as one binary ([stack.md](https://github.com/umpty/handbook/blob/main/stack.md), step 3). Rust would need an asynchronous HTTP stack for the same.

## Scope

- `layerdust`: what takes the space, by kind and by project.
- `layerdust list`: everything, with its size, what its removal frees, its project, its last use and a verdict.
- `layerdust why <name>`: one thing in detail.
- `layerdust clean`: the plan, a question, the removal. Without names only what is certainly not needed. With names only what is named.

## Verdicts

| Verdict | What gets it |
|---|---|
| Not needed | An image without a name and without a hash name, that no container uses or mounts, that no image is made from and no service wants, and that is older than a day by every sign that Docker gives. Build cache that no build used for a week, and that nothing newer is made on |
| By name | Everything else that could go: images with a name, images pulled by their hash, stopped containers, volumes, recent build cache |
| In use | Images that a container runs or mounts, also a stopped one, volumes that a container mounts, containers that run, build cache of a running build |

A volume never goes without its name.

The date in an image is only what its builder wrote there. Docker gives a build a date with a fraction of a second, and a tool that sets the date by hand, for example with `SOURCE_DATE_EPOCH`, gives a whole second. So a date is trusted only with a fraction, when it is not older than Docker and not older than a layer below. Where the daemon tells more, the latest counts: when the image was built here, when it got its last name, and what it noted about loading and pulling. An image without a date to trust has no known age and goes by name only.

One case is left. On overlay2 the daemon notes nothing when an image without a name is loaded from a file with `docker load`, also in Docker 29.10. When its date looks real, it has the age of its making, and `clean` can take it right after the loading.

`--pullable` takes an image only when the registry gives exactly this one under each of its names. That an older image is still there under its hash does not count, because a project asks for the name. The registry is asked again right before the removal.

## Non goals

- Podman, Windows containers and Kubernetes nodes. Podman is refused, because it stores and removes in another way.
- Looking inside images, volumes or logs, shortening logs, moving data.
- Running on a schedule by itself. `--yes` and the exit code are there for whoever does.
- Remembering anything between runs.

## Updates

One command installs and updates it on Linux and macOS, with the umpty installer or Homebrew. Nothing is stored between runs, so there is nothing to migrate.

## Budgets

| Budget | Target | Measured by |
|---|---|---|
| Start, median of 9 runs of `--version` | under 50 ms | `TestDaemonBudgets` |
| Overview with 200 images, median of 9 runs | under 5 s | `TestDaemonBudgets` |
| Sizes against the disk | between 5 percent too low and 2 percent too high, with real images of many small files 12 percent too low on overlay2 | `TestDaemonFreesWhatIsPromised`, `TestDaemonWithRealImages` |

## Entry points

| Input | Defended against |
|---|---|
| Arguments | Parsed into types before anything is asked. A wrong address is never repeated, because it can hold a password |
| Docker settings and contexts | Read, never written. The name of a context is hashed before it becomes a path. A context that turns the check of the certificate off is refused |
| ssh | The host is a separate argument behind `--`, and never starts with a dash |
| Answers of the daemon | Limited in size, checked on type, redirects are refused. Loops in parents end. Every name is written with its invisible characters spelled out, so that it cannot deceive |
| Instructions of images and build cache | They can hold passwords. They are compared in memory and never shown |
| Options of volumes | They can hold passwords. Never shown |
| Logs | At most 64 MB of each is read, over a network 1 MB, to count it. Never shown |
| The registry | Asked only with `--ask-registry` or `--pullable`, by the daemon, without the password of the user |

What can change between the plan and the removal is looked at again right before each removal:

- An image is looked at with its names, and with the containers that run or mount it. On the store of containerd each name then goes together with the hash of the image. The daemon takes such a pair only while it is true, so a name that moves to a new image at that moment stays with it.
- The older stores know no such pair. There the last name goes by the ID of the image, without force. The daemon refuses that when the image has a second name or a container, and it never takes another image. The names before the last one are each looked at first, and go as they are.
- An image without a name gets one of this program first, because the daemon removes an image with its last name only: one that got a name meanwhile stays. An interrupted run can leave the name `layerdust.invalid/leftover`. The next one takes it away, and never the image with it.
- When the daemon refuses halfway, the names that went are given back, except one that belongs to a newer image by now. When that fails too, the message has the commands that do it.
- A container has to have the same state and the same times, a volume the same date and the same size.
- Build cache is removed by the daemon with the same limit of time, so what was used since stays.

Two moments are left that the daemon gives no way to close, both of about a millisecond:

- On the older stores, for an image with several names: when one of them that is not the last moves to a newly built image just between the look and the removal, that new image goes with it. The answer of the daemon shows it, and the program says so and fails. When the new image has a second name, it loses only this one, and that is not noticed.
- A container that mounts an image by its name, made just between the look and the removal: the daemon does not protect the image then when it is removed by its hash. The container holds the files and starts all the same, but the image is gone from the list.

## Choices

- **Nothing without a name counts as needed, everything with a name does.** A name is the only sign Docker has that somebody wants an image. Age says nothing: the oldest image can be that of the project of next week.
- **A range instead of a guess.** The daemon does not say which layers the build cache holds. They are found by comparing the instructions, the order and the sizes. Where two images fit, the program gives the least and the most.
- **An upper limit instead of a promise.** Docker measures the length of files in volumes, and nobody but root on the machine of the daemon can measure what they take. So nothing is promised at least, and the size says `up to`.
- **The clock of the daemon.** All ages are compared with the time of the daemon, because that of the user can be off.
- **No removal of stopped containers by default**, although `docker system prune` does it: they hold files, a log and settings that nothing else has.

## Deviations

- **No Windows build.** Named pipes were never tried. On Windows it works inside WSL.
- **`list` and the overview exit 0** whatever they find. They make a list and do not judge.

## Done

- What `clean` promises comes free on the disk of every supported combination of version and store, within the budget above.
- A test that brings each thing into use before each request of a removal finds it still there.
- Images of stopped containers and of projects that are down, images that only exist here, anonymous volumes with data and the cache of a running build survive `clean --yes`.
- Every option, exit code and JSON field is documented and tested.
