# ORC plugin for Layer

The [Layer](https://layer.ai) plugin for [ORC](https://github.com/layerai/orc), the Open Runtime
for Creatives. It builds a project's assets with Layer: images, video, audio and 3D, on any model
Layer offers, paid in Creative Units from your workspace.

> Status: early. The plugin is a generator, a judge, storage, a feed of Layer's trends, a
> publisher to Meta ads and Google Ads, and a metrics source for what it published; the other plugin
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
  generate:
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
| `recipe` naming a Layer tool, such as `image.upscale` | A run of that tool: see [Tools](#tools) |
| Any other `image.*`, `video.*`, `audio.*` or `three_d.*` recipe | An inference of that modality |
| `params.model` | `base_model_id`; else the model the route names; else `config.models.<modality>`; else Layer's recommended model for the modality |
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
prompt, so it shows in the Layer app and can be trained like any other. The plugin reports the set's
ID to orc, which keeps it in the project's state with a key of the entity's images and passes it
back on every build: the set is made once, and Layer is never asked to find it. Changing the
entity's images makes a new set, and the old one stays as it was. A set archived in Layer stops the
build until it is restored or the entity changes; a set deleted in Layer is made again.

Input files are uploaded to Layer through orc, straight from its store; the plugin never reads
them. Each upload's file ID goes to orc's state the same way, so a file is uploaded once, and an
output the plugin stored is used as it is, without another upload.

Each asset's run goes to orc's state too, under the asset. With an orc that shows links to the
services, its report opens each run's session, each reference set and each file in the Layer app.
The links need the workspace's name in the app, which the plugin reads from Layer once per call
that makes something; with a `config.base_url` that is not a Layer stack's API over https, things
are reported without links.

## Tools

A recipe that names one of Layer's tools runs that tool, with the models and settings the Layer app
gives it:

```yaml
version: orc/v1
kind: Asset
name: key_art_story
recipe: image.reframe
from: asset.key_art
aspect_ratio: "9:16"
```

| Makes | Tools |
| --- | --- |
| Images | `image.create`, `generate_pbr_materials`, `texture`, `skybox`, `game_tile`, `gif`, `svg`, `nine_slice`, `sprite_sheet` |
| Images, from an image | `image.edit`, `remove_background`, `upscale`, `reframe`, `camera_angle`, `split_layers`, `parallax_layers`, `inpaint`, `relight`, `restyle`, `vectorize`, `remove_text`, `translate_text`, `edit_text`, `erase`, `expression`, `try_on`, `pixelate`, `denoise`, `restore`, `colorize`, `segment`, `mask` |
| Video | `video.create`; from an image, `camera_move`, `lipsync_image` |
| Video, from a video | `video.edit`, `upscale`, `reframe`, `extend`, `remove_background`, `erase`, `interpolate`, `lipsync`, `sound_effects`, `music`, `subtitles`, `dub`, `insert`, `object_swap`, `character_swap`, `motion_transfer`, `restyle`, `from_3d`, `relight`, `segment`, `denoise`, `deblur`, `hdr` |
| Audio | `audio.tts`, `music`, `sfx`; from audio, `inpaint`, `extend`, `restyle`, `denoise`, `voice_change`, `separate`, `isolate` |
| 3D | `three_d.create`; from a mesh, `remesh`, `animate`, `rig`, `retexture`, `segment`, `uv_unwrap`; from a world, `from_world` |
| Worlds and shaders | `world.create`, `shader.create` |

A tool your workspace cannot run is an error. A recipe that names no tool, such as `image.key_art`,
is a plain inference; when it looks like a misspelled tool, the plugin logs a warning. Route
`world.create` and `shader.create` by name: Layer makes those only with tools.

**Fields.** The asset's other fields are the tool's on the model it runs on, as Layer's API lists them
at `GET /v2/workspaces/{workspace_id}/inference-tools/{tool}/inference-schema`. A field the tool does not take is
an error that lists the ones it does, before anything is uploaded or charged. `aspect_ratio` also
takes a ratio such as `"9:16"`, and `duration: 6s` is `duration_seconds`. `batch_size`,
`reference_sets`, `source_transform` and `masked_edit_output` are fields of the run itself. A dub
with `per: locale` takes its `target_language` from the locale.

**Files.** An edit works on the first file of the right kind in `from`. The rest go where the model
takes them: fields it requires first, then what a run starts from, then references. A file with no
place is an error. To decide yourself, name the input, which must also be in `from` or `uses`:

```yaml
version: orc/v1
kind: Asset
name: snowy_gate
recipe: image.inpaint
prompt: fresh snow on the roof
from: [asset.key_art, material.roof_mask, asset.snow_study]
source: asset.key_art
mask: material.roof_mask
guidance_file_reference_image: asset.snow_study    # or a list
```

An entity still reaches the run as its reference set, except where the model requires an image, such
as the person in `video.character_swap`: there its images are the files.

**Prompt.** As for any asset, except that `audio.tts` speaks only the asset's `prompt` or, without
one, its copy.

**Model.** `model` on the asset; else the route's model; else `config.models` for the tool
(`image.upscale: ...`); else `config.models` for its modality, if the tool runs on that model; else
the tool's default in Layer.

A model the tool cannot run on is an error when the asset, the route or `config.models` for the tool
names it. A route as wide as `"image.*"` with a model covers tools such as `image.upscale` too, so
give those a route of their own:

```yaml
routes:
  generate:
    "image.*": { plugin: layer, model: flux-1.1-pro }
    "image.upscale": layer
```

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

## Trends as a feed

With `routes.feeds: {"layer://": layer}`, a feed can follow the trends Layer tracks:

```yaml
version: orc/v1
kind: Feed
name: trends
source: layer://trends/top/tiktok?limit=10
use: inspiration
on_change: propose
---
version: orc/v1
kind: Asset
name: banner
recipe: image.banner
prompt: A festival banner
from: [feed.trends#8a1f2c3e-...]    # one trend, by its Layer ID
```

| Source | Trends |
| --- | --- |
| `layer://trends` | Creative trends, the patterns Layer distills from mobile game UA video ads |
| `layer://trends/top` | Trends charting on any public board |
| `layer://trends/top/<board>` | Trends charting on one board, such as `tiktok`, `youtube` or `google-trends` |

Add `?search=winter` to narrow either kind by a full-text search, and `?limit=` for how many
trends to keep: 25 by default, 100 at most.

orc pins the trends in `orc.lock`, and the feed's `on_change` policy decides when a newer list
replaces them. The snapshot keeps each trend's ID, type, board, title, summary, tags, genres and
countries, sorted by ID. It leaves out ranks and match counts, so a board that only reorders its
trends changes nothing. An asset built from one trend gets its title and summary in the prompt,
and is rebuilt only when that trend changes.

## Importing what you made in Layer

A team that made images, video or audio in Layer before it used orc can adopt them instead of
generating them again. Give an asset an `Import` with the ID of an inference or a file in the
workspace:

```yaml
version: orc/v1
kind: Import
name: key_art
to: asset.key_art
id: 3f2a9c1e-...     # an inference ID, or a file ID
```

`orc plan` shows it as `< asset.key_art  import 3f2a9c1e-...`, and `orc build` makes the
inference's outputs, or the file, the asset's outputs at its current hash. Nothing is generated and
nothing is charged. An inference still running is polled until it finishes. `orc state import
asset.key_art 3f2a9c1e-...` does the same at once, without a document, once what the asset is made from is built.

| Import | What happens |
| --- | --- |
| An inference that finished | Its outputs become the asset's, in order |
| An inference still running | orc polls it like one it started |
| A file | It becomes the asset's one output, once Layer has finished processing it |
| A file of the wrong kind | Refused: an `image.*` asset takes images, `video.*` video, `audio.*` audio, and `3d.*` anything else |
| An ID the workspace does not have | Refused, naming the workspace |

A file Layer knows the SHA-256 of goes into orc's state under that hash, so an asset built from
the imported one uses the Layer file instead of uploading it again. After the import, the asset is
orc's like any other: changing its prompt or inputs generates it again.

## Keeping outputs and state in Layer

With `storage: layer`, a project's outputs are files in a Layer project, so everyone who builds the
project against it shares them. Keep the state there too, with orc's built-in `http` state store
and the project's ORC states:

```yaml
# project.yaml
storage: layer
state:
  type: http
  address: https://api.app.layer.ai/api/v2/workspaces/7c1f.../projects/9a2e.../orc-states/main
plugins:
  layer:
    source: layerai/orc-plugin-layer
    version: "~> 0.2"
    config:
      workspace: 7c1f...
      project: 9a2e...          # the Layer project that keeps the outputs
```

```sh
export ORC_CREDENTIAL_LAYER=pat_...    # for the plugin
export ORC_STATE_HTTP_TOKEN=pat_...    # for orc's http state store, the same token
```

| ORC | Layer |
| --- | --- |
| An output, `sha256:<hex>` | A file in `config.project`, uploaded with that SHA-256. Layer checks the bytes |
| An output's Layer file | Its ID, which orc keeps in its state and passes back with the output |
| Whether the storage holds an output | `POST /v2/workspaces/{workspace}/files/batch-get` with the IDs orc kept. A file counts when it has the output's hash, is in the project, and its upload finished |
| Uploading an output | An upload session the plugin opens; orc sends the bytes to Google Cloud Storage |
| Downloading an output | The file's URL on Layer's media host, which orc fetches and checks against the hash |
| The state | `GET` and `PUT` on `/projects/{project}/orc-states/{key}`, with `If-Match`, so builders never lose each other's records |

The state's key (`main` above) names a branch or environment: point another branch at another key
to build it apart. Layer processes the media types it knows (images, video, audio, 3D) and keeps
any other file, such as a placeholder's JSON or a PDF, as uploaded, up to 100 MB.

Files on Layer's media host are reachable by anyone who has their URL, whether or not the project
is members-only. Only project members can read a file's details by its ID or read the state.

## Publishing to Meta ads

`orc publish` ships `meta.*` deliverables as Layer channel exports to an ad account Layer is
connected to (connect Meta in the Layer app under Customize, Connectors first). Each deliverable
instance becomes an ad in the ad set its target is configured for, made paused for its owners to
turn on in Ads Manager.

```yaml
# project.yaml
routes:
  publish:
    "meta.*": layer
plugins:
  layer:
    source: layerai/orc-plugin-layer
    config:
      workspace: 7c1f...
      publish:
        "meta.*":
          account: { ad_account_id: act_1234567890, ad_set_id: "120210000000000" }
          options: { page_id: "1029384756" }      # for an ad set that promotes no Page
          link: https://play.google.com/store/apps/details?id=com.example.game
        "meta.reels":                              # a target of its own goes in another ad set
          account: { ad_account_id: act_1234567890, ad_set_id: "120210000000001" }
```

| ORC | Layer |
| --- | --- |
| Publishing an instance | `POST /v2/workspaces/{workspace}/channel-exports` on `meta_ads`, placement `meta_ads:generic`: Meta runs the ad wherever its ad set does. Its files go first, unless Layer holds them already (with `storage: layer`) |
| The creative name | The export's `name`. Layer ends the ad's name with the export's code, `ff_poster_en_v2 [E-1a2b3c4d]`, and finds the ad by it when a step is retried, so Meta never gets a second ad |
| The text | `primary_text` and `headline` become the ad's primary text and headline; a field Meta has no place for is left out, with a warning |
| Waiting for it | `GET /channel-exports/{id}` until it is `published` or `failed` |
| What orc keeps | The channel export's ID, the ad's link in Ads Manager, and the ad's coded name as an alias of the creative name, so metrics that report it match |
| A new version | A new export with `replaces_id`: Layer pauses the old ad once the new one is up |
| Retiring an instance | `POST /channel-exports/{id}/retire`: Layer pauses the ad, and never deletes it |

Publishing sends an idempotency key per instance and version, so a retried publish never makes a
second ad.

## Publishing to Google Ads

`google_ads.*` deliverables go the same way, as paused Demand Gen ads in the ad group their target
is configured for (connect Google Ads in the Layer app first). An instance with a video becomes a
video ad, any other an image ad.

```yaml
# project.yaml
routes:
  publish:
    "google_ads.*": layer
plugins:
  layer:
    config:
      publish:
        "google_ads.*":
          account: { customer_id: "3330000000", campaign_id: "72", ad_group_id: "95" }
          options:
            demand_gen_ad:                         # defaults every ad starts from
              business_name: Cozy Games
              descriptions: ["Play free today."]
          link: https://play.google.com/store/apps/details?id=com.example.game
          logos: [7f9c2ba4-e88f-4b6a-a1b3-6f1d2c3e4a5b] # Layer file IDs of square logos
```

| ORC | Layer |
| --- | --- |
| Publishing an instance | A channel export on `google_ads`, placement `google_ads:demand_gen_image` or `google_ads:demand_gen_video` |
| Each file's slot | A video fills `YOUTUBE_VIDEO`; an image the slot of its target's aspect ratio: `1.91:1` landscape, `1:1` square, `4:5` portrait, `9:16` tall portrait. A target sets one ratio, or one per image. The logos follow, in `LOGO` |
| The creative name | The ad's name in its ad group, and the export's `name`, which Layer ends with the export's code |
| The text | `headline` and `title` go first in the ad's headlines, `description` and `primary_text` in its descriptions, `long_headline` in a video ad's long headlines, ahead of the configured defaults, 5 of each at most; a field the ad has no place for is left out, with a warning |
| The link | `link` is the ad's final URL, unless `demand_gen_ad.final_url` sets one |
| A new version, retiring | As on Meta: Layer pauses the old ad. Needs Layer to retire Google Ads exports ([layerai/app#12926](https://github.com/layerai/app/pull/12926)) |

Layer checks the ad as Google would (a logo, the text's lengths, an image ad's landscape or square
image) before any file goes up, and refuses it with words that say what to fix.

## Metrics of what it published

`orc metrics import` reads how the ads did from Layer's daily results of its channel exports, one
row per ad per day it delivered, as Meta reports it. Route the targets you publish with Layer to
it:

```yaml
# project.yaml
routes:
  publish:
    "meta.*": layer
  metrics:
    "meta.*": layer
```

| ORC | Layer |
| --- | --- |
| Reading a period | `GET /v2/workspaces/{workspace}/channel-exports/results`, 31 days at a time, up to today and at most 37 months back |
| Matching | By the result's name, or its channel export's `code` against the code the publisher's alias ends with (`ff_poster_en_v2 [E-1a2b3c4d]`), so a renamed ad still matches; or by the creative name before Layer's code, for ads published before aliases were recorded. Other ads in the workspace are left out |
| Metrics | Layer's `values`, by name, unchanged: `spend` (in the ad account's currency, its major unit), `impressions`, `clicks`, `installs`, `video_views`, `video_p25` to `video_p100`. A metric Layer says cannot be summed is left out, with a warning |
| Dimensions | `ad` (the Meta ad ID) and `currency` |
| The row's ID | The channel export's ID, as orc keeps it for the publication |
| Settling | Meta revises recent days, so each import reads the last 7 days again |

Each day is the ad account's day, as Meta reports it. Reading results needs Meta's insights
granted to Layer's Meta connection; without it, Layer refuses the whole read and the import says
why.

## Approving an asset in Layer

An asset with `review: approve` waits for a person to approve it in Layer before orc builds what is
made from it. Layer runs the review in a slot of `config.project`, which reviews need:

```yaml
# assets.yaml
version: orc/v1
kind: Asset
name: key_art
recipe: image.key_art
prompt: the yeti at the festival gate
review: approve
review_timeout: 3d   # optional: fail the asset if nobody approves it in time
```

1. The plugin runs the asset as usual. Once the run is done, it opens a slot in the project
   offering the run's files, in the session the run went to. Layer notifies the project's members.
2. orc prints the session's link, builds everything not made from the asset, and exits with code
   3 (or keeps polling at a terminal; see `orc build --input`).
3. A person opens the link and approves one of the files, or makes another in the session and
   approves that. The file takes the workspace's approved status.
4. The next `orc build` collects the approved file as the asset's output, records who approved it,
   and builds what is made from it. Approving a file other than the one offered rebuilds what is
   made from the asset; approving the same one builds nothing again.

An asset already built that gains `review: approve` generates nothing: its files are offered in a
new session named after the asset. A slot canceled in Layer fails the asset. When orc stops
waiting, because the timeout passed or the asset dropped its review, the plugin cancels the slot,
or the run when the slot is not open yet.

| orc | Layer |
| --- | --- |
| A review starts | `POST /v2/workspaces/{workspace}/projects/{project}/slots`, with the asset as the label and the job as the ref, so a retry finds the same slot |
| orc polls | `GET .../slots?ref=` or `GET .../slots/{slot}`: `open` waits, `filled` is approved, `canceled` fails |
| The approved file | `GET /v2/workspaces/{workspace}/files/{file}` |
| orc stops waiting | `POST .../slots/{slot}/cancel` |
| Files already built | uploaded (or reused by the ID orc kept), then `POST /v2/workspaces/{workspace}/sessions` |

`reviewed_by` in orc's state is the Layer principal ID of the person who approved.

## Config

| Key | Meaning |
| --- | --- |
| `workspace` | Required. The Layer workspace that runs and pays for generations |
| `models` | Base model per modality, `{ image: flux-dev, video: ... }` |
| `batch_size` | Outputs per asset, 1 by default |
| `session` | Session name in the Layer app, `orc` by default |
| `max_creative_units` | The most one run may cost, by Layer's estimate; 25 by default |
| `rules` | Scoring rule per test, `{ test.brand: <rule ID or name> }`, for tests whose rule is not named like the test |
| `project` | A Layer project ID: the project that keeps the outputs with `storage: layer` (required then), whose scoring rules judge tests as well as the workspace's, and where people approve assets with `review: approve` (required then) |
| `min_score` | The score from 0 to 100 a case must reach when its rule sets no threshold |
| `publish` | Where `orc publish` sends deliverables, by target pattern (`meta.reels`, `meta.*`, `*`): `{ account, options, link, logos }`, following Layer's channel schema. See [Publishing to Meta ads](#publishing-to-meta-ads) and [Publishing to Google Ads](#publishing-to-google-ads) |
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
