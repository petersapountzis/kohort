# Contributing

Start with the [local development guide](local-development.md). Use an
isolated test cluster for end-to-end tests.

## Review features before they reach main

Maintainers arrange an independent agent review for every feature, including
direct pushes. A separate agent reviews the implementation, tests, generated
files and documentation against the requirements. Address findings and have
material revisions reviewed again before merging or pushing. Record the
review outcome and checks in the pull request or handoff.

## Keep docs in sync with main

The documentation site publishes from `main`. Review each change for its
effect on users and operators. Update the relevant guides, examples and
chart READMEs alongside changes to APIs, defaults, permissions, installation
or behavior. Keep the root README and quickstart accurate for the published
release and mark features that require a newer checkout.

Run `task docs:build` before pushing. Check the affected pages and examples
against the change. The strict build checks the site structure, but it
cannot tell whether an example still works.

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
