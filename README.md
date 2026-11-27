# ruyi-deck

`ruyi-deck` is the Release Engineering CLI tool for openRuyi, managing package repositories (`Repo`), distribution releases (`Releases`), and historical archives (`Archive`).

## V1.0 Capabilities

- **Rolling Repo Sync** (`ruyi-deck repo sync rolling`): Sync `rva20`, `rva23`, and `x86_64` repos via DNF 4 `reposync`, automatically distinguishing staged initial sync from in-place incremental `--delete` sync.
- **Rolling Repo Archive** (`ruyi-deck repo archive rolling`): Archive local Rolling Repos into `<archive_root>/<archive.repo_root>/<archive.repo.rolling>/YYYY/MM/DD/<target>` via `file://` URLs without `--delete`.
- **Dailybuild Release** (`ruyi-deck releases create dailybuild`): Fetch artifacts from Static URL, GitHub Actions ZIP, GitHub Release Asset, and RPM repositories (`rpm2cpio` + GNU `cpio`), generate per-target `SHA256SUMS` and `index.html`, publish via same-filesystem rename, manage the `current` symlink, and enforce calendar-day retention (default 7 days).

## Requirements

- **Build**: Go 1.23+
- **Runtime**: Linux (`cmd/ruyi-deck/main.go` and `internal/fsutil/path_linux.go` are Linux-only; cross-compilation from macOS/other platforms is supported)
- **External tools on Linux**:
  - DNF 4 + `reposync` plugin (for Repo sync/archive)
  - `rpm2cpio` and GNU `cpio` (when selected Dailybuild targets contain RPM sources)

## Build

```sh
make build ARCH=amd64 VERSION=1.0.0
make build ARCH=arm64 VERSION=1.0.0
make build ARCH=riscv64 VERSION=1.0.0
```

Binaries are written to `bin/ruyi-deck-linux-<arch>` with `CGO_ENABLED=0 GOOS=linux`.

## Configuration & Deployment

```text
/opt/ruyi-deck/
├── ruyi-deck
└── config/
    ├── config.yaml
    └── dailybuild-artifacts.yaml
```

Create local deployment files from the public samples:

```sh
cp config/config.sample.yaml config/config.yaml
cp config/dailybuild-artifacts.sample.yaml config/dailybuild-artifacts.yaml
```

Update `artifact_manifest` in `config/config.yaml` to `dailybuild-artifacts.yaml`, replace sample paths/URLs, and configure tokens locally (never commit local configs or secrets).

## Usage

```sh
ruyi-deck --help
ruyi-deck version
ruyi-deck --version

ruyi-deck repo sync rolling --target rva20,rva23 --dry-run
ruyi-deck repo archive rolling --target rva23 --date 2026-11-12 --dry-run
ruyi-deck releases create dailybuild --target rva20,rva23 --date 2026-11-12 --dry-run
ruyi-deck --config /opt/ruyi-deck/config/config.yaml releases create dailybuild
```

## Testing

Run the full unit test suite and static analysis on Linux:

```sh
go test ./...
go vet ./...
```

## License

[MulanPSL-2.0](LICENSE)
