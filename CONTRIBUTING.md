# Contributing to the ORC plugin for Layer

This repository follows the [ORC contributing guide](https://github.com/layerai/orc/blob/main/CONTRIBUTING.md):
the same Code of Conduct, pull request process and [DCO](https://developercertificate.org/) sign-off
(`git commit -s`). What is specific here:

- The plugin is a thin client of Layer's public API. Logic that decides what a model should do
  lives in Layer, not here.
- Never commit credentials, workspace IDs or test accounts. Tests that call Layer read their
  credentials from the environment and are skipped without them.
- Problems with the Layer platform itself go to Layer support; problems with this plugin go to
  this repository's issues.

## License

By contributing, you agree that your contributions are licensed under the [Apache License 2.0](LICENSE).
