# ORC plugin for Layer

The [Layer](https://layer.ai) plugin for [ORC](https://github.com/layerai/orc), the Open Runtime
for Creatives. It lets an ORC project use Layer for any of the work the engine hands to plugins,
and claims the `layer://` URI scheme.

> Status: early and private. This repository holds the design until the `orc` plugin protocol
> exists; there is no code to run yet.

## What it provides

Each plugin type is a thin client of Layer's public API. A project can route any subset of its
work here and the rest elsewhere.

| Plugin type | What Layer does | Layer API it calls |
| --- | --- | --- |
| Backend | Stores outputs in Layer storage, with history, provenance and shared build locks for teams | File upload and download |
| Provider | Runs a recipe: model selection, reference sets applied to whichever model wins, trained styles, CU pricing | Model runs, price estimates, reference sets |
| Judge | Scores outputs for model-judged tests: brand fidelity, character consistency, ad-policy risk | Output scoring rules |
| Publisher | Ships deliverables to connected ad accounts, social pages, stores, Drive and Slack | Exports to channels, campaigns |
| Feed | Resolves `layer://trends` and other Layer sources to pinned snapshots, and reports changes | Trends |
| Results | Returns performance rows keyed by deliverable | Campaign results |
| Targets | Supplies placement specs Layer keeps current | Channel placements |

## Mapping ORC to Layer

| ORC | Layer |
| --- | --- |
| Project | Project |
| `Entity` | Reference set; `type` is its category, `refs` its input files, `prompt` its auto prompt text |
| `Copy` | The project's copy field |
| `Asset`, `Deliverable` | Project nodes, with the current file for each |
| Deliverable shipped as an ad | Campaign creative and placement, then a publication |
| `orc.lock` | Mirrored by the server-side lock; the repo's lock wins when a repo is connected |

## Configuration

```yaml
# project.yaml
plugins:
  layer: { source: layerai/orc-plugin-layer, version: "~> 0.1", config: { workspace: <workspace id> } }
backend: layer
routes:
  build: { "*": layer }
  judge: layer
  publish: { "meta.*": layer, "tiktok.*": layer }
  feeds: { "layer://": layer }
```

Credentials come from the environment (`LAYER_API_KEY`) or a local credentials file, never from
the project.

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md). Every commit needs a DCO sign-off (`git commit -s`), and
everyone follows the [Code of Conduct](CODE_OF_CONDUCT.md). Report security issues privately, as
[SECURITY.md](SECURITY.md) describes.

## License

[Apache License 2.0](LICENSE). Copyright 2026 Layer AI, Inc.
