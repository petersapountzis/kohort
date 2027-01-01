# Contributing

Start with the [local development guide](local-development.md). Use an
isolated test cluster for end-to-end tests.

## Change the API

Edit the Go types and validation markers in `api/v1alpha1`. Run
`make manifests generate` and review the resulting schema and DeepCopy
changes. Run `make lint-fix` and `make test` before submitting Go changes.

## Preview the documentation

Install [uv](https://docs.astral.sh/uv/) and [Task](https://taskfile.dev/).
Use a checkout with release tags. From the repository root, run

```sh
task docs:serve
task docs:build
```

The preview reloads on edits. The strict build writes to `site/`. Edit
Markdown in `docs/` or the corresponding chart README. The build reads
the generated CRDs and chart defaults directly. Release pages use the
files at each version tag.
