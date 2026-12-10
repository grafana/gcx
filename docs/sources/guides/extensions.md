---
title: Use and publish extensions
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Install, run, update and publish gcx extensions.
keywords:
  - gcx
  - extensions
  - plugins
_build:
  list: false
noindex: true
weight: 40
---

# `gcx` extensions

`gcx` extensions are git repositories that provide additional gcx commands.

{{< admonition type="warning" >}}
`gcx ext` is [experimental](../../overview/#experimental-commands): its commands, the manifest format and the extension SDK may change without notice.
{{< /admonition >}}

{{< admonition type="warning" >}}
Extensions are third-party programs. They run with your permissions and have the same access as you, including to the credentials `gcx` has saved. Grafana Labs does not review or support them. Only install extensions that you have reviewed and trust.
{{< /admonition >}}

## Install extensions

You can install an extension from any git repository. `gcx` installs the latest release tag and downloads the executable listed in the extension's manifest:

```shell
gcx ext install https://github.com/example/gcx-hello.git
```

You will be asked to confirm the install. Use `--force` or set `GCX_AUTO_APPROVE` to skip the confirmation.

`gcx ext` requires git for installing extensions. git URLs starting with `https://`, `ssh://` and `user@host:path` are accepted. For a private repository, use a git credential helper or an SSH URL, because `gcx` rejects URLs with credentials in them - like `https://user:token@...`.

## Run extensions

Run extensions with `gcx ext <extension-name>`.

Flags for `gcx` go before the extension name, and every argument after it is passed to the extension:

```shell
# --name world passed to the extension
gcx ext hello --name world

# --context prod is passed to gcx
gcx --context prod ext hello
```

By default, `gcx` commands run by the extension use the same context used when the extension is called.

Manage installed extensions with these commands:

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

`gcx` installs extensions under `$XDG_DATA_HOME/gcx/extensions`, which defaults to `~/.local/share/gcx/extensions`.

## Build an extension

We have tried to make it as easy as possible to build and share your own extensions. We provide a small SDK to help your extension interact with gcx, and extensions can be installed from any git repository.

Build the extension with the [Go extension SDK](https://github.com/grafana/gcx/tree/main/extsdk). Extensions in other languages must implement the SDK's gRPC protocol.

While you develop the extension, install it from its local directory. Add a simple `gcx-extension.yaml` whose `path` points at your build; `gcx` runs that file in place, so rebuilding needs no reinstall. You can leave this "local" path entry in the manifest when you release it.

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

## Publish an extension

Once you are ready to share your extension, you will need to add release rows to `gcx-extension.yaml`, and downloadable builds for each OS and architecture your extension supports. The `gcx ext install` and `gcx ext update`  commands use tags to know whether there is something to update to, so you will need to use tags to version your extensions. The manifest tells gcx where the relevant binaries are available. There is guidance below on creating builds for multiple architectures.

### The extension manifest

Below is an example manifest, along with a description of what each property is for.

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
| `name` | The command name, made up of lowercase letters, digits and hyphens. It can't be one of the `gcx ext` verbs: `describe`, `help`, `info`, `install`, `list`, `run`, `search`, `uninstall` or `update`. |
| `version` | The extension version, using semVer. |
| `description` | A short description of the extension, shown by `gcx ext list`. |
| `minGCXVersion` | Optional. The oldest `gcx` version supported by the extension. |
| `platforms` | One entry per OS and architecture, using Go's `GOOS` and `GOARCH` names. |
| `platforms[].url` | An `https://` URL of the executable, or of a `.tar.gz`, `.tgz` or `.zip` archive holding it. |
| `platforms[].sha256` | Optional. The hex SHA-256 checksum of the file at `url`, which `gcx` checks the download against. Archives carry their own checksums, so it's most useful for bare executables. Wrap the checksum in "quotes": YAML reads a checksum made only of digits as a number. |
| `platforms[].bin` | The executable's path inside the archive. Required for archives. |
| `platforms[].path` | An executable relative to the manifest, used only by local installs. `os` and `arch` can be `*`. |

### Release a version

You can use [GoReleaser](https://goreleaser.com) to build for each platform at once. `gcx` is built with it, so refer to `gcx`'s [`.goreleaser.yaml`](https://github.com/grafana/gcx/blob/main/.goreleaser.yaml) for references. You can ignore the Docker and signing sections in there.

Here is an example workflow you could use to release extensions on GitHub:

1. (One time only:) Add a `.goreleaser.yaml` to the extension's repository:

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

1. Update `version` and the `url` of each `platforms` row in the manifest for the new release. Set `bin` to `hello`, or `hello.exe` for Windows.

1. Commit the manifest, tag it, and publish the release. GoReleaser needs a `GITHUB_TOKEN` with permission to create releases:

   ```shell
   git commit -am "release v0.1.0"
   git tag v0.1.0
   git push origin main v0.1.0
   goreleaser release --clean
   ```
