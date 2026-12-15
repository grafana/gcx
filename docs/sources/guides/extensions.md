---
title: Use and publish gcx extensions
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Install, run, update, and publish gcx extensions.
keywords:
  - gcx
  - extensions
  - plugins
weight: 40
---

# Use and publish `gcx` extensions

`gcx` extensions are executables that add commands to `gcx`. You install an extension from a git repository or a local directory. The repository holds a manifest, `gcx-extension.yaml`, which tells `gcx` where to download the executable for your OS and architecture.

{{< admonition type="warning" >}}
`gcx ext` is [experimental](../../overview/#experimental-commands): its commands, the manifest format, and the extension SDK may change without notice.
{{< /admonition >}}

{{< admonition type="warning" >}}
Extensions are third-party programs. They run with your permissions and have the same access as you, including to the credentials `gcx` has saved. Grafana Labs doesn't review or support them. Only install extensions that you have reviewed and trust.
{{< /admonition >}}

## Install extensions

`gcx` installs an extension from the repository's highest semantic version tag, such as `v1.2.0`, and ignores pre-release tags. It then downloads the executable listed in the manifest at that tag:

```shell
gcx ext install https://github.com/example/gcx-hello.git
```

`gcx` asks you to confirm the install. To skip the confirmation, use `--force` or set `GCX_AUTO_APPROVE=true`. In agent mode, the install fails unless you use one of them.

Installing from a repository requires git. `gcx` accepts `https://`, `ssh://`, `file://`, and `user@host:path` URLs. For a private repository, use a git credential helper or an SSH URL. `gcx` rejects URLs that contain credentials, such as `https://user:token@...`.

To download release assets from a private GitHub repository, `gcx` uses the `GH_TOKEN` or `GITHUB_TOKEN` environment variable, or your git credential helper for `github.com`, such as the one `gh auth setup-git` configures. `gcx` downloads artifacts hosted anywhere else without credentials.

## Run extensions

Run an extension with `gcx ext <EXTENSION_NAME>`.

`gcx` flags go before the extension name. Every argument after the name is passed to the extension:

```shell
# --name world is passed to the extension
gcx ext hello --name world

# --context prod is passed to gcx
gcx --context prod ext hello
```

The `gcx` commands an extension runs use the same context, configuration file, and agent mode that you called the extension with, unless the extension overrides them.

## Manage extensions

Use these commands to list, update, and uninstall extensions:

```shell
# list all installed extensions
gcx ext list

# update all installed extensions
gcx ext update

# update a specific extension
gcx ext update hello

# uninstall an extension
gcx ext uninstall hello
```

`gcx ext update` installs the latest semantic version tag when it's newer than the installed one. It skips extensions installed from a local directory.

`gcx` installs extensions under `$XDG_DATA_HOME/gcx/extensions`, which defaults to `~/.local/share/gcx/extensions`.

## Build an extension

To ease the process of building your own extension, use the available [Go extension SDK](https://github.com/grafana/gcx/tree/main/extsdk). Extensions in other languages must implement the SDK's [gRPC protocol](https://github.com/grafana/gcx/blob/main/extsdk/proto/extension.proto).

While you develop, install the extension from its local directory. Add a `gcx-extension.yaml` with a `path` entry that points at your build:

```yaml
name: hello
version: 0.1.0
platforms:
  - os: "*"
    arch: "*"
    path: bin/hello
```

```shell
go build -o bin/hello .
gcx ext install .
gcx ext hello
```

`gcx` runs the executable in place, so you don't need to reinstall after a rebuild. If you change the manifest, run `gcx ext uninstall hello` and install it again. You can keep the `path` entry in the manifest when you publish: `gcx` uses it only for local installs.

## Publish an extension

To share an extension, add a `platforms` entry with a download `url` for each OS and architecture you support, and tag each release with a semantic version. `gcx` reads the manifest at the tag, so commit the manifest before you tag. Use the same version in the tag and in `version`, because `gcx ext list` shows `version`.

### Extension manifest

This example manifest has release entries for two platforms and a `path` entry for local development:

```yaml
name: hello
version: 0.1.0
description: Say hello to a Grafana stack
minGCXVersion: 0.7.0
platforms:
  - os: darwin
    arch: arm64
    url: https://github.com/example/gcx-hello/releases/download/v0.1.0/hello_darwin_arm64.tar.gz
    bin: hello
  - os: linux
    arch: amd64
    url: https://github.com/example/gcx-hello/releases/download/v0.1.0/hello_linux_amd64.tar.gz
    bin: hello
  - os: "*"
    arch: "*"
    path: bin/hello
```

| Field | Description |
| :- | :- |
| `name` | The command name. It must start with a lowercase letter and contain only lowercase letters, digits, and hyphens. It can't be a reserved name: `describe`, `help`, `info`, `install`, `list`, `run`, `search`, `uninstall`, or `update`. |
| `version` | The extension version, as a semantic version. |
| `description` | Optional. A short description, shown by `gcx ext list`. |
| `minGCXVersion` | Optional. The oldest `gcx` version the extension supports. |
| `platforms` | One entry per OS and architecture. Each entry needs exactly one of `url` or `path`. |
| `platforms[].os`, `platforms[].arch` | Go's `GOOS` and `GOARCH` names, such as `linux` and `amd64`. Entries with a `path` can use `*`. |
| `platforms[].url` | An `https://` URL of the executable, or of a `.tar.gz`, `.tgz`, or `.zip` archive that contains it. |
| `platforms[].sha256` | Optional. The hex SHA-256 checksum of the file at `url`. `gcx` rejects a download that doesn't match. Quote the value, because YAML reads a checksum made only of digits as a number. |
| `platforms[].bin` | The executable's path inside the archive. Required for archives. For a bare executable, `gcx` names the file after the extension. |
| `platforms[].path` | An executable relative to the manifest, used only by local installs. |

### Release a version

You can use [GoReleaser](https://goreleaser.com) to build for each platform at once. `gcx` is built with GoReleaser, so you can use its [`.goreleaser.yaml`](https://github.com/grafana/gcx/blob/main/.goreleaser.yaml) for reference. You can ignore its Docker and signing sections.

To release an extension on GitHub:

1. Once per repository, add a `.goreleaser.yaml`:

   ```yaml
   version: 2
   project_name: hello
   builds:
     - binary: hello
       env: [CGO_ENABLED=0]
       goos: [linux, darwin, windows]
       goarch: [amd64, arm64]
   archives:
     - formats: [tar.gz]
       name_template: "{{ .ProjectName }}_{{ .Os }}_{{ .Arch }}"
       format_overrides:
         - goos: windows
           formats: [zip]
   ```

1. In the manifest, update `version` and the `url` of each release entry. Windows URLs end in `.zip`. Set `bin` to `hello`, or `hello.exe` for Windows.

1. Commit the manifest, tag it, and publish the release. GoReleaser needs a `GITHUB_TOKEN` with permission to create releases:

   ```shell
   git commit -am "release v0.1.0"
   git tag v0.1.0
   git push origin main v0.1.0
   goreleaser release --clean
   ```
