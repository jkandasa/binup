# binup

A small Go utility that keeps locally-installed CLI binaries up-to-date with their GitHub releases. Tools are described declaratively in a YAML file: one global install directory, plus a per-tool entry with the repo, version-check command, and the release-asset filename for each platform.

CLI is built on [cobra](https://github.com/spf13/cobra), so `--help`, shell completions, and standard subcommand discovery work out of the box.

## Features

- Detects the currently-installed version by running a user-supplied command and parsing its output.
- Queries the GitHub `releases/latest` API and compares versions numerically.
- Downloads only when an upgrade is needed.
- Extracts `.tar.gz` / `.tgz` / `.zip` archives, or installs a raw binary as-is.
- Atomic install: writes to a temp file then renames into the destination, preserving `0755`.
- Per-platform asset mapping (`linux/amd64`, `darwin/arm64`, etc.) using Go's `GOOS/GOARCH`.
- Optional `GITHUB_TOKEN` support to avoid API rate limits.
- Cobra-based CLI with `update`, `list`, and `version` subcommands.

## Build

Build with embedded version metadata:

```
go build -ldflags "\
  -X main.version=0.1.0 \
  -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo none) \
  -X main.date=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  -o binup .
```

Without `-ldflags`, the binary still builds and reports `version=dev commit=none date=unknown`.

Requires Go 1.21+. Dependencies (`github.com/spf13/cobra`, `gopkg.in/yaml.v3`) are pulled in automatically.

## Commands

```
binup --version                  # print version (cobra built-in)
binup version                    # same, as a subcommand
binup list                       # show bin_dir and configured tools
binup update                     # update every tool in the config
binup update rtk gh              # update only the named tools
binup update --dry-run           # show what would change, download nothing
binup -c path/to/config.yaml ... # use a non-default config (default: binup.yaml)
binup completion bash            # generate shell completions (bash/zsh/fish/powershell)
binup help [command]             # detailed help
```

`binup update` exits `0` when every selected tool succeeded, `1` if any failed (other tools still get processed).

## Configuration

`binup.yaml` (default path; override with `-c`):

```yaml
bin_dir: ~/bin           # global install directory; ~ is expanded

tools:
  - name: rtk
    repo: rtk-ai/rtk
    binary: rtk                          # output filename in bin_dir (default: name)
    version_command: "rtk --version"     # shell command; {bin} expands to the dest path
    # version_regex: '(\d+\.\d+\.\d+)'   # optional override of the version-extraction regex
    assets:
      linux/amd64:  rtk-x86_64-unknown-linux-musl.tar.gz
      linux/arm64:  rtk-aarch64-unknown-linux-gnu.tar.gz
      darwin/amd64: rtk-x86_64-apple-darwin.tar.gz
      darwin/arm64: rtk-aarch64-apple-darwin.tar.gz
    # archive_path: rtk                  # path of the binary inside the archive (default: binary)
```

### Field reference

| Field | Required | Description |
|---|---|---|
| `bin_dir` | yes | Directory where all managed binaries live. Created if missing. `~` is expanded. |
| `tools[].name` | yes | Logical name; used for CLI selection and as the default binary name. |
| `tools[].repo` | yes | GitHub `owner/repo`. |
| `tools[].binary` | no | Output filename inside `bin_dir`. Defaults to `name`. |
| `tools[].version_command` | yes | Shell command to print the current version. `{bin}` is replaced with the absolute destination path. |
| `tools[].version_regex` | no | Regex with one capture group to extract the version. Default: `(\d+\.\d+\.\d+(?:[-+][\w.]+)?)`. |
| `tools[].assets` | yes | Map of `GOOS/GOARCH` → release-asset filename. |
| `tools[].archive_path` | no | Path of the binary inside the archive (matched on basename or full path). Defaults to `binary`. Ignored for raw-binary releases. |

### Adding another tool

1. Pick a release on GitHub, note the asset filename for each OS/arch you care about.
2. Append a new entry under `tools:` with the repo, the version command, and the asset map.
3. Run `binup update --dry-run <name>` to confirm detection, then `binup update <name>` to install.

Example for `gh`:

```yaml
- name: gh
  repo: cli/cli
  version_command: "gh --version"
  assets:
    linux/amd64: gh_2.55.0_linux_amd64.tar.gz
  archive_path: gh   # basename match — works regardless of subdir
```

## Environment variables

- `GITHUB_TOKEN` — sent as `Authorization: Bearer ...` to the GitHub API. Optional, but recommended to dodge the 60/hr unauthenticated rate limit.

## How version detection works

`version_command` is run via `sh -c`, combined stdout+stderr is captured, and the configured (or default) regex is applied. The first capture group is the version. If the command fails — e.g. the binary isn't installed yet — the tool is treated as "not installed" and the latest release is downloaded unconditionally.

## How updates are applied

1. Resolve current version via `version_command`.
2. `GET https://api.github.com/repos/<repo>/releases/latest`.
3. Strip a leading `v` from the tag, compare segment-by-segment as integers.
4. If the latest is newer, find the asset whose `name` equals `assets[<goos>/<goarch>]`.
5. Download it to a temp dir, extract the binary (or use it as-is), copy to `<bin_dir>/<binary>.tmp` with mode `0755`, then `rename` to the final path.

## Project layout

```
main.go       # entry point — calls Execute()
cmd.go        # cobra commands: root, update, list, version
updater.go    # config loading + per-tool update logic
binup.yaml    # example config
```

## Limitations

- Asset filenames are matched literally — no glob/template support yet. If a project bumps the version into the filename (`tool_1.2.3_linux_amd64.tar.gz`), the config must be updated each release. Files whose name is stable across releases (rtk's `rtk-x86_64-unknown-linux-musl.tar.gz`) work without changes.
- Pre-release / draft releases are not consulted; only `releases/latest` is used.
- No checksum or signature verification yet.
- Version comparison is numeric on dotted segments; pre-release suffixes like `-rc1` are dropped before comparing.
# binup
