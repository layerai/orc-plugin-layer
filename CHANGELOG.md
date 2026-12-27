# Changelog

## [0.4.1](https://github.com/layerai/orc-plugin-layer/compare/v0.4.0...v0.4.1) (2026-12-27)


### Bug Fixes

* keep reference sets and uploads made before a run is refused ([#33](https://github.com/layerai/orc-plugin-layer/issues/33)) ([6b83ca4](https://github.com/layerai/orc-plugin-layer/commit/6b83ca4eb0d4f22aa6aa584fe3015358b299168d))

## [0.4.0](https://github.com/layerai/orc-plugin-layer/compare/v0.3.0...v0.4.0) (2026-12-22)


### ⚠ BREAKING CHANGES

* a recipe that matches a tool's name, such as audio.tts, audio.music or video.edit, runs the tool. Its fields are the tool's, so some names differ: inference_steps, not num_inference_steps.

### Features

* approve assets in Layer slots, for orc reviews ([#32](https://github.com/layerai/orc-plugin-layer/issues/32)) ([5833bd3](https://github.com/layerai/orc-plugin-layer/commit/5833bd38cce3c308bed420577c884a8c474de075))
* metrics from Layer's daily results, and the coded ad name as an alias ([#23](https://github.com/layerai/orc-plugin-layer/issues/23)) ([e165faa](https://github.com/layerai/orc-plugin-layer/commit/e165faab03ede9ebc0b1bae21d4ca03515f3c1b6))
* publish google_ads.* deliverables as paused Demand Gen ads ([#24](https://github.com/layerai/orc-plugin-layer/issues/24)) ([f21d25e](https://github.com/layerai/orc-plugin-layer/commit/f21d25e166b4ff8261c4828648331a3d2e33febb))
* report Layer app links with resources, and each asset's run ([#30](https://github.com/layerai/orc-plugin-layer/issues/30)) ([b01aae3](https://github.com/layerai/orc-plugin-layer/commit/b01aae347ba6a9eb97fe7011806e2982d287430a))
* report the Meta ad's name, code included, to orc ([#22](https://github.com/layerai/orc-plugin-layer/issues/22)) ([7cbd142](https://github.com/layerai/orc-plugin-layer/commit/7cbd142550c19387b3fe19a6e1681fc7376418b3))
* run Layer's tools from recipes that name them ([#28](https://github.com/layerai/orc-plugin-layer/issues/28)) ([1bdd51e](https://github.com/layerai/orc-plugin-layer/commit/1bdd51e9a0e2f403ed82ab159726585b8a97efdf))


### Bug Fixes

* **deps:** build on layer-go v0.6.0 ([#27](https://github.com/layerai/orc-plugin-layer/issues/27)) ([0adc68f](https://github.com/layerai/orc-plugin-layer/commit/0adc68f7c80639547bee3e6d2a4a3a6560a0d901))
* run plain generations on the model the route names ([#31](https://github.com/layerai/orc-plugin-layer/issues/31)) ([c1a7704](https://github.com/layerai/orc-plugin-layer/commit/c1a7704b6e9d95b2c48a5b7e1f047d4b1643cad0))

## [0.3.0](https://github.com/layerai/orc-plugin-layer/compare/v0.2.0...v0.3.0) (2026-12-18)


### ⚠ BREAKING CHANGES

* rename to generator and storage, and import Layer inferences and files ([#20](https://github.com/layerai/orc-plugin-layer/issues/20))

### Features

* publish to Meta ads through Layer channel exports ([#21](https://github.com/layerai/orc-plugin-layer/issues/21)) ([5f78a37](https://github.com/layerai/orc-plugin-layer/commit/5f78a37ea0010bd319854d507d881f46d02d0baa))
* rename to generator and storage, and import Layer inferences and files ([#20](https://github.com/layerai/orc-plugin-layer/issues/20)) ([587d626](https://github.com/layerai/orc-plugin-layer/commit/587d62637e4c22e1dc96b89ff8db23dbd1e4ae21))
* resolve layer://trends feeds, and prompt with feed values ([#18](https://github.com/layerai/orc-plugin-layer/issues/18)) ([98bd2b9](https://github.com/layerai/orc-plugin-layer/commit/98bd2b91c903f904e4be928bcbf6c5775e2b59c7))

## [0.2.0](https://github.com/layerai/orc-plugin-layer/compare/v0.1.1...v0.2.0) (2026-12-16)


### Features

* check stored outputs by the file IDs orc keeps, not by hash ([#15](https://github.com/layerai/orc-plugin-layer/issues/15)) ([17ca3fd](https://github.com/layerai/orc-plugin-layer/commit/17ca3fdcd3c04f9a2e9e372a61166408e54ddb31))
* entities become reference sets in Layer ([#12](https://github.com/layerai/orc-plugin-layer/issues/12)) ([b0382c8](https://github.com/layerai/orc-plugin-layer/commit/b0382c83253f7803fe3587f27879087759a6f678))
* judge orc tests with Layer's output scoring rules ([#11](https://github.com/layerai/orc-plugin-layer/issues/11)) ([dd30c5e](https://github.com/layerai/orc-plugin-layer/commit/dd30c5ebc9bd503b74b6e94246b786f187ec6805))
* keep Layer IDs in orc's state instead of finding them in Layer ([#14](https://github.com/layerai/orc-plugin-layer/issues/14)) ([8cb6419](https://github.com/layerai/orc-plugin-layer/commit/8cb64197bb58901e61b6699f7d61982e8a4a1bf6))
* refuse runs above a spending limit ([#8](https://github.com/layerai/orc-plugin-layer/issues/8)) ([47ff9b3](https://github.com/layerai/orc-plugin-layer/commit/47ff9b3dfc38363b9bf4f53a60b83315fd53d710))
* store outputs in a Layer project ([#13](https://github.com/layerai/orc-plugin-layer/issues/13)) ([22c7ea8](https://github.com/layerai/orc-plugin-layer/commit/22c7ea8e1ede9de09eef245be2a20b153ce39c26))

## [0.1.1](https://github.com/layerai/orc-plugin-layer/compare/v0.1.0...v0.1.1) (2026-12-16)


### Bug Fixes

* attach plugin.wasm before publishing a release ([#6](https://github.com/layerai/orc-plugin-layer/issues/6)) ([7005a1c](https://github.com/layerai/orc-plugin-layer/commit/7005a1cf12968c950b8078a1a44c0aed7b081a2f))

## 0.1.0 (2026-12-16)


### Features

* Layer provider ([#3](https://github.com/layerai/orc-plugin-layer/issues/3)) ([b57212c](https://github.com/layerai/orc-plugin-layer/commit/b57212c70c1da4557c215f76db9697cad3198f16))

## Changelog
