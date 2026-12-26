# JSON

`--json` prints one document. Sizes are bytes. Times are UTC in the form of RFC 3339. Fields can be added. None is renamed or removed within a major version. A field that has nothing to say is left out where the table says "optional".

## Every document

| Field | Meaning |
|---|---|
| `daemon.address` | Where the daemon listens, without a password |
| `daemon.version` | Its version |
| `daemon.driver` | What stores the layers |
| `daemon.containerd` | Whether that is the image store of containerd |
| `unmeasured` | Sentences about what is not in the sizes. Not in the documents of `clean` |

## layerdust --json

| Field | Meaning |
|---|---|
| `sizes.images`, `sizes.containers`, `sizes.logs`, `sizes.volumes`, `sizes.build_cache`, `sizes.total` | What each kind takes, with shared layers counted once. `build_cache` is what only the build cache holds |
| `up_to` | Which of these sizes are no more than an upper limit: `containers`, `volumes`, `total` |
| `projects[].name` | A Compose project or a stack, `shared by projects` or `no project` |
| `projects[].state` | `running`, `stopped`, `down`, or empty for the last two |
| `projects[].size` | What only this project holds |
| `projects[].up_to` | Optional. That size is an upper limit |
| `unneeded.frees_at_least`, `unneeded.frees_at_most` | What `layerdust clean` frees |
| `unneeded.unknown_layers` | Layers that go with it and for which Docker gives no size |

## layerdust list --json and layerdust why --json

| Field of `items[]` | Meaning |
|---|---|
| `kind` | `image`, `container`, `volume` or `cache` |
| `id` | Optional. Build cache is listed in groups, which have none |
| `name` | The first name |
| `names` | Optional. All names of an image |
| `projects` | Optional. The projects it belongs to |
| `size` | What it takes, with what it shares |
| `up_to` | Optional. `size` is an upper limit, because Docker gives the length of files. A file with holes takes less |
| `frees_at_least`, `frees_at_most` | What comes free when only this goes |
| `log_size` | Optional. The part of `size` that is the log of a container |
| `log_partial` | Optional. The log takes more than `log_size`, because not all of it was read |
| `log_unlimited` | Optional. The log grows without a limit |
| `count` | Optional. The number of pieces in a group of build cache |
| `created` | Optional. When it was made |
| `last_used` | Optional. When a container or a build last used it. Docker does not note this for images |
| `verdict` | `not needed`, `by name` or `in use` |
| `reason` | Why, for people. It can change |
| `pullable` | Optional, with `--ask-registry`. Whether a registry gives back exactly this image |

## layerdust clean --json

With `--dry-run` it is the plan. Otherwise it is what happened, and the sizes are those of what went.

| Field | Meaning |
|---|---|
| `frees_at_least`, `frees_at_most`, `unknown_layers` | As above, for everything together |
| `items[].kind`, `items[].id`, `items[].name`, `items[].names`, `items[].count`, `items[].reason`, `items[].frees_at_least`, `items[].frees_at_most` | As above, for one thing |
| `items[].only_name` | Optional. Only this name goes, and the image stays under another |
| `items[].removed` | Whether it is gone. Always false in a plan |
| `items[].already` | Optional. It was gone before this run removed it, so it is not in the sizes |
| `items[].kept` | Optional. Why it is still there, for people |
