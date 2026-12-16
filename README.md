# ORC plugin for Layer

The [Layer](https://layer.ai) plugin for [ORC](https://github.com/layerai/orc), the Open Runtime
for Creatives. It builds a project's assets with Layer: images, video, audio and 3D, on any model
Layer offers, paid in Creative Units from your workspace.

> Status: early. The plugin is a provider and a judge; the storage backend and the other plugin
> types follow.

## Use it

```yaml
# project.yaml
plugins:
  layer:
    source: layerai/orc-plugin-layer
    version: "~> 0.1"
    config:
      workspace: 7c1f...       # your Layer workspace ID
routes:
  build:
    "image.*": layer
    "video.*": layer
```

```sh
export ORC_CREDENTIAL_LAYER=pat_...   # Settings, Personal Access Tokens in the Layer app
orc init      # installs the plugin and shows what it asks for
orc build
```

`orc init` asks you to approve what the plugin may do:
- **Hosts:** `*.layer.ai` (the API and generated media) and `storage.googleapis.com` (uploads).
- **Credential:** `layer`, your Personal Access Token.

orc adds the token to the plugin's requests to Layer's API itself. The plugin never sees it, and
it is never sent to storage.

## What it does with an asset

| ORC | Layer |
| --- | --- |
| `recipe: image.*`, `video.*`, `audio.*`, `3d.*` | An inference of that modality |
| `params.model` | `base_model_id`; else `config.models.<modality>`; else Layer's recommended model for the modality |
| `prompt`, plus the prompts of the entities it uses | The prompt. An asset with no prompt, such as text to speech, uses its copy |
| An entity's images | Its reference set, which Layer applies as each model allows: reference images, a trained style, or prompt text |
| An upstream asset's output | The starting point: `init_image`, `first_frame`, `init_video` or `init_audio`, by modality and media type |
| `params.duration: 6s` | `duration_seconds` |
| Any other `params` | Passed as Layer inference fields; an unknown field is an error that names it |

Before each run the plugin asks Layer for its price, and refuses a run estimated above
`config.max_creative_units` (25 by default), before anything is charged: some video models cost
about 100 CU for a 5-second clip. Each asset asks for one output (`config.batch_size` changes that), and every run appears in the
Layer app under the session `orc` (`config.session`). Submissions carry an idempotency key, so a
retried submit returns the first run instead of paying for another. An interrupted `orc build`
resumes the runs it started.

Each entity becomes a reference set in your workspace, named after the entity and described by its
prompt, so it shows in the Layer app and can be trained like any other. The plugin finds it again by
a key of its images (an external ref in the `orc` namespace), and makes it once: changing the
entity's images makes a new set, and the old one stays as it was. A set archived in Layer stops the
build until it is restored or the entity changes.

Input files are uploaded to Layer through orc, straight from its store; the plugin never reads
them.

## What it does with a test

With `routes.judge: layer`, `orc test` judges each case with one of your workspace's **output
scoring rules**: a standard you write in the Layer app, judged by a vision model against the
rule's prompt and reference images, scoring each file from 0 to 100.

| ORC | Layer |
| --- | --- |
| A test, such as `test.brand` | The rule `config.rules` maps it to, by ID or name; else the rule named `brand` or `test.brand` |
| The deliverable's built files | Uploaded through orc and scored against that rule, in one scoring run per case |
| Pass | Every file scores at least the rule's threshold, or `config.min_score` when the rule has none |
| Score and reasons | The lowest file's score, and the judge's rationale for each file |

The rule decides what is judged, so write it to mean what the test says: the test's type,
assertion and entity are not sent to Layer yet. Layer scores images, video and 3D; a case with
none of those is refused. Scoring spends Creative Units; `orc test` says how many cases it will
send and asks first. orc keeps each verdict and judges a case again only when the test, the
output or the judge changes.

## Config

| Key | Meaning |
| --- | --- |
| `workspace` | Required. The Layer workspace that runs and pays for generations |
| `models` | Base model per modality, `{ image: flux-dev, video: ... }` |
| `batch_size` | Outputs per asset, 1 by default |
| `session` | Session name in the Layer app, `orc` by default |
| `max_creative_units` | The most one run may cost, by Layer's estimate; 25 by default |
| `rules` | Scoring rule per test, `{ test.brand: <rule ID or name> }`, for tests whose rule is not named like the test |
| `project` | A Layer project ID: judge with its scoring rules as well as the workspace's |
| `min_score` | The score from 0 to 100 a case must reach when its rule sets no threshold |
| `base_url` | Another Layer stack's API |

## How it is built

The plugin uses the [Layer Go SDK](https://github.com/layerai/layer-go), generated from Layer's
OpenAPI schema, with an HTTP transport that sends every request through orc's `orc_http`, and
the [ORC SDK](https://github.com/layerai/orc/tree/main/sdk). `internal/inference` maps ORC requests
to Layer's and Layer's errors to the plugin protocol's; it builds and tests natively.

```sh
mise install
go test ./...                    # unit tests, and the end-to-end test against a fake Layer
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o plugin.wasm .
```

The end-to-end test builds the plugin with `-tags orctest`, which adds local hosts to its
permissions, and runs it in `orc` (pinned in `go.mod` as a tool) against a fake of Layer's API and
of storage. Releases attach `plugin.wasm` and `plugin.wasm.sha256`, which `orc init` downloads.

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md). Every commit needs a DCO sign-off (`git commit -s`), and
everyone follows the [Code of Conduct](CODE_OF_CONDUCT.md). Report security issues privately, as
[SECURITY.md](SECURITY.md) describes.

## License

[Apache License 2.0](LICENSE). Copyright 2026 Layer AI, Inc.
