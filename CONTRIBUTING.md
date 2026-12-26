# Contributing

This project follows the [umpty handbook](https://github.com/umpty/handbook). Read `process.md` there before the first change.

```sh
make check
```

runs the lint, tests and audit of CI. `make fmt` formats. A change is ready when `make check` passes.

## Requirements

- [Go](https://go.dev/dl/); the toolchain is pinned in `.go-version` and `make` fetches it
- make and `jq`
- A C compiler, which the race detector needs on Linux and Windows
- `make setup` installs the remaining tools into `.tools`
- Docker, for the tests against a real daemon. They are left out where there is none

## Tests against a daemon

The tests remove images, containers, volumes and build cache. They never do that on the daemon of your machine: `scripts/daemon` starts another one in a container, with the port 23750 open on this machine only, and gives it a label. The tests refuse every daemon without that label.

```sh
scripts/daemon
LAYERDUST_DAEMON=tcp://127.0.0.1:23750 go test -count=1 -v -run Daemon ./cmd/layerdust
scripts/daemon stop
```

`LAYERDUST_DOCKER` chooses the version of Docker, and `LAYERDUST_STORE` is `overlay2` or `containerd`. The workflow `versions` runs them on every combination that is supported.

## Deviations

- There is no Windows build. Named pipes were never tried here, and on Windows the program works inside WSL.
