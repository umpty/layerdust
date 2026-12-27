<img src=".github/logo.svg" width="72" height="72" alt="">

# layerdust

Explains what takes the disk space of Docker and removes only what is certainly not needed.

## Install and update

```sh
curl -fsSL https://raw.githubusercontent.com/umpty/install/main/install.sh | sh -s -- layerdust
```

Run the same command again to update. With Homebrew: `brew install umpty/tap/layerdust` and `brew upgrade`. For Linux and macOS, and on Windows inside WSL.

## Usage

```sh
layerdust
```

```
Docker 29.10.2, overlayfs in containerd, unix:///var/run/docker.sock

           SIZE  WHAT         COUNT
         5.1 GB  images          11
        28.7 kB  containers       3
        91.1 MB  logs             3
   up to 229 MB  volumes          2
         544 MB  build cache     40
   up to 6.0 GB  together

           SIZE  PROJECT             STATE
   up to 1.0 GB  shop                running
         448 MB  blog                down
         3.2 GB  shared by projects
         707 MB  no project

Certainly not needed: 126 MB. To see and remove it: layerdust clean
```

That says what takes the space, with shared layers counted once. The next ones say what each thing frees and why it can go or not, explain one thing, and remove:

```sh
layerdust list
layerdust list volumes
layerdust why node:22
layerdust clean --dry-run
layerdust clean
```

`clean` shows its plan and asks. In a script, `--yes` answers. What it does not take by itself goes when it is named, and then nothing else goes:

```sh
layerdust clean --image blog-app --volume blog_uploads
layerdust clean --cache --cache-age 30d
layerdust clean --pullable
```

`--pullable` asks the registries which unused images they still give under each of their names, exactly as they are here, and takes those. An image stays when its name gives a newer one by now, because a project that is down would start with that. The registries learn the names of these images then. `layerdust help clean` describes every option. A name can also be the first 12 letters of an ID, as `docker` prints it, but not less. `--json` works everywhere, see [docs/json.md](docs/json.md). `layerdust completions <shell>` prints a completion script and `layerdust man` the manual page.

It finds the daemon the way `docker` does, with `DOCKER_HOST`, contexts and ssh, or takes `--host` and `--context`.

### What goes and what stays

| Goes with `clean` | Goes only when it is named | Never goes |
|---|---|---|
| Images without a name that no container uses, older than a day | Images with a name, also of a project that is down | What a container uses or mounts, also a stopped one |
| Build cache that was not used for a week | Images pulled by their hash | Containers that run |
| | Stopped containers | Build cache of a running build |
| | Volumes, with or without a name | |

Everything is looked at again right before it goes. An image that got a name or a container since the plan stays, and so does a volume whose size changed. A name that moved to a new image stays with that one. When something could not go as planned, the exit code is 1 and the message says what and why.

### Compared with docker system prune

`docker system prune` also removes stopped containers, with the files in them. With `-a --volumes` it removes the images of every project that is down, also when they were built here, and anonymous volumes with their data. On overlay2 it removes images that were pulled by their hash.

`docker system df` disagrees with the disk. On the machine of the example it said 7.1 GB where the disk held 6.0 GB, and on a smaller one 0.35 GB where it held 0.54 GB. It leaves out logs, and on overlay2 the base images that only the build cache still holds. [docs/brief.md](docs/brief.md#where-docker-system-df-and-prune-are-wrong) has the list. The sizes here are compared with `du` on the disk of the daemon, for Docker 20.10 to 29.10, by the tests of this project.

### What it cannot know

- Docker does not note when an image was last used. The list shows when its last container ran, or `unknown`.
- Docker does not say which layers the build cache holds. Where it is not certain, a size is a range, or has a `<` in front of it.
- Docker gives the length of the files in a volume, and on overlay2 also of those in a container. A file with holes, like the disk of a virtual machine or some databases, takes less. So these sizes, and what comes free, say `up to`.
- On overlay2 Docker counts bytes, and the disk gives whole blocks. With many small files an image takes more: 7 percent on the machine of the example, there 4.0 GB instead of 3.8 GB.
- Files that the daemon itself has lost track of.
- Docker 28.5 with the store of containerd sometimes says that build cache shares nothing with an image when it does. Then the sizes are off by those layers. What goes and what stays does not depend on it.
- Since when an image is here. The date in an image is the one of its making, and some builds set it by hand. Newer versions of Docker tell more. Without a certain date an image without a name stays until it is named.
- On overlay2, when an image without a name was loaded from a file. Docker does not note that there, so such an image has the age of its making, not of its loading.
- Over a network it reads only 1 MB of each log, and says which are longer. `--log-limit 1G` reads more.

### Docker Desktop

What comes free is space on the disk of the daemon. With Docker Desktop that disk is one file on the Mac, `Docker.raw`. Measured with Docker Desktop 4.35: after 1.6 GB was removed, the file gave them back to macOS within 6 seconds. Its length stays what it was, up to the limit in the settings, so look at `du -h` and not at `ls -l`. Windows was not measured.

### Logs

By default the log of a container grows without a limit. `list` shows where one takes more than the container itself. Docker cannot limit it afterwards: give `--log-opt max-size=10m --log-opt max-file=3` to `docker run`, or the same under `logging` in the Compose file, and make the container again.

## Development

```sh
make check
```

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE)
