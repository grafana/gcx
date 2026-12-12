# Contributing to gcx's SDK

You can contribute to gcx's SDK by participating in discussions, helping us triage existing issues, improving documentation, reporting bugs or suggesting new functionality. We welcome your help, whether this is your first contribution or you've worked on gcx before.

For discussions, join `#gcx` on [Grafana Community Slack](https://grafana.slack.com/archives/C0AUPDVAGSC) or create an issue in this repository.

## Releasing `extsdk`

Releasing a new version of `extsdk` just means pushing a new tag for the module:

```shell
git fetch origin main --tags
git tag extsdk/vX.Y.Z origin/main
git push origin extsdk/vX.Y.Z
```

`extsdk` releases should be done alongside `gcx` releases, and changelog items for the SDK should be included in gcx's changelog, with updates prefixed with `[extsdk]`.

`extsdk` is released independently of gcx. Increase the version in the tag using semantic versioning conventions.
