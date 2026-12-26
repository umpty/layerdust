<img src=".github/logo.svg" width="72" height="72" alt="">

# layerdust

Explains what takes the disk space of Docker and removes only what is certainly not needed.

Not released yet.

## Install and update

```sh
curl -fsSL https://raw.githubusercontent.com/umpty/install/main/install.sh | sh -s -- layerdust
```

Run the same command again to update. With Homebrew: `brew install umpty/tap/layerdust` and `brew upgrade`.

## Usage

```sh
layerdust
layerdust list
layerdust why node:22
layerdust clean --dry-run
layerdust clean
```

`clean` shows its plan, asks, and looks at everything again right before it goes. In a script, `--yes` answers. `layerdust help clean` describes every option.

## Development

```sh
make check
```

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE)
