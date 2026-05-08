# AGENT.md — binup

## Project purpose

`binup` is a Go CLI tool that keeps locally-installed binaries up-to-date with their GitHub releases. A YAML config file declares a global install directory and per-tool entries; `binup update` downloads, extracts, and atomically installs the latest (or pinned) release for each tool.

## Build

```
make build             # requires Go 1.21+; produces ./binup
make build VERSION=0.1.0
make clean
```

The binary embeds `version`, `commit`, and `date` via ldflags. Use `make build` rather than `go build` directly so those values are populated.

## File map

| File | Role |
|---|---|
| `main.go` | Entry point — calls `Execute()` |
| `cmd.go` | Cobra commands: `root`, `update`, `list`, `status`, `version` |
| `updater.go` | Config structs, GitHub API, download/extract/install logic |
| `binup_sample.yaml` | Reference config — copy to `binup.yaml` alongside the binary |
| `Makefile` | `build` and `clean` only |
| `.goreleaser.yaml` | Multi-platform release pipeline |
| `.github/workflows/release.yml` | CI: tagged release + rolling `devel` pre-release |

## Key design decisions

### Config location
`defaultConfigPath()` in `cmd.go` uses `os.Executable()` so the config is always looked up next to the binary, not the working directory. Override with `-c path/to/config.yaml`.

### Version command rewriting
`currentVersion()` in `updater.go` rewrites the first token of `version_command` to the absolute managed binary path when it matches the bare binary name. This ensures the managed binary is checked, not whatever happens to be first on `$PATH`. Use `{bin}` for explicit control.

### Pinned vs unpinned version comparison
- **Unpinned**: `compareVersions()` does numeric semver comparison, stripping pre-release suffixes.
- **Pinned**: `versionEqual()` does exact string comparison (case-insensitive, `v`-prefix stripped). This correctly handles pre-release tags like `1.0.0-rc1`.

### Asset resolution order
`download_url` → `asset` template → `assets[GOOS/GOARCH]` map

`download_url` bypasses GitHub asset lookup entirely (needed for tools like Helm whose tarballs live on a CDN, not attached to the GitHub release).

### Archive extraction
Both `extractTarGz` and `extractZip` match on `filepath.Base(hdr.Name)`, so binaries in subdirectories (e.g. `linux-amd64/helm`) are found automatically. `archive_path` supports the same `{os}`, `{arch}`, `{version}`, `{tag}` placeholders as asset templates (needed for yq, which names its binary `yq_linux_amd64` inside the archive).

### Atomic install
`installBinary()` writes to `dest + ".tmp"` then calls `os.Rename`, preserving `0755` permissions and avoiding a torn binary.

### Temp directory cleanup
Each install creates a unique subdirectory under `tmp_dir` (default `/tmp`) via `os.MkdirTemp`. It is removed with `defer os.RemoveAll` regardless of success or failure.

### GitHub token
`gh_token` in config is written to `GITHUB_TOKEN` env at load time if the env var is not already set. The env var always takes precedence.

## Common development tasks

### Add a new global config field
1. Add field to `Config` struct in `updater.go`.
2. Use it in `runUpdate` / `runStatus` in `cmd.go`.
3. Document in README global fields table and `binup_sample.yaml`.

### Add a new per-tool field
1. Add field to `Tool` struct in `updater.go`.
2. Thread it through `updateTool()` or `currentVersion()` as needed.
3. Document in README per-tool fields table and add a config example if warranted.

### Add a new template placeholder
1. Add a `strings.ReplaceAll` line in `renderAsset()` in `updater.go`.
2. Document in the README placeholder table.

### Add a new archive format
1. Add a case in `extractBinary()` in `updater.go`.
2. Implement an `extractXxx()` function following the same pattern as `extractTarGz` / `extractZip`.

### Add a new subcommand
1. Declare a `*cobra.Command` var in `cmd.go`.
2. Wire it up in `init()` with `rootCmd.AddCommand(...)`.

## Testing manually

```bash
make build
cp binup ~/bin/
cp binup_sample.yaml ~/bin/binup.yaml   # edit with real tools
binup list
binup status
binup update --dry-run
binup update
```

Set `GITHUB_TOKEN` or add `gh_token` to `binup.yaml` to avoid the 60 req/hr unauthenticated API rate limit.

## Release process

- **Tagged release**: push a `v*` tag → GitHub Actions runs `goreleaser release --clean` → binaries attached to the release.
- **Rolling devel**: push to `main` → snapshot build → `devel` pre-release deleted and recreated with the new artifacts.

Asset names are stable (`binup-linux-amd64.tar.gz`, no version in filename) so `binup` can self-update with a fixed `asset` template.
