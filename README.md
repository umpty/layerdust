<img src=".github/logo.svg" width="72" height="72" alt="">

# layerdust

Explains what takes the disk space of Docker and removes only what is certainly not needed.

Not released yet.

## Install and update

Linux and macOS:

```sh
curl -fsSL https://raw.githubusercontent.com/umpty/install/main/install.sh | sh -s -- layerdust
```

Windows:

```powershell
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/umpty/install/main/install.ps1))) -Name layerdust
```

Run the same command again to update. With Homebrew: `brew install umpty/tap/layerdust` and `brew upgrade`.

## Usage

```sh
layerdust
```

## Development

```sh
make check
```

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE)
