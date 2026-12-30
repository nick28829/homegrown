# Contributing

You need Go 1.26, Docker and Make. Run this once after cloning, so that commit messages are checked as you commit:

```bash
make setup
```

| Command | What it does |
|---|---|
| `make build` | Builds `bin/homegrown` |
| `make ui` | Builds the web interface into `ui/dist/`, which `make build` then includes. Everything else works without it |
| `make test` | Runs the unit tests |
| `make lint` | Checks Go code, shell scripts and workflows |
| `make -C test/faults test` | Runs the real binary on simulated servers and lets them fail. Needs Docker, takes about 6 minutes |
| `make docs` | Writes `docs/commands.md` from the program. Needed after changing commands or options |
| `make website` | Builds the website into `website/dist/` |
| `make snapshot` | Builds the release packages into `dist/` without publishing |

### Web interface

Vite shows changes at once. Run `go run ./cmd/homegrown ui --port 7480` on a computer that is signed in to a garden, and in `ui/` run `npm ci` and `npm run dev`. Open Vite's address with the `#local=…` part that the first command printed.

### Documentation

The pages are markdown files in `docs/`. The website shows those that `docs/README.md` lists above the part for contributors, and uses that list as its menu. Tests check that all links work and that all commands in the pages exist.

To see changes at once, run `npm ci` and `npm run dev` in `website/`. Changes on `main` are published by themselves.

## Commits

Each commit makes one complete change and passes the tests on its own. Pull requests are merged by rebase, so every commit ends up on `main`.

Messages follow [Conventional Commits](https://www.conventionalcommits.org), because versions and release notes are generated from them:

```text
feat(network): connect servers through a relay
```

| Type | Release notes | Version before 1.0 |
|---|---|---|
| `feat` | Features | minor, 0.1.0 to 0.2.0 |
| `fix`, `perf` | Bug fixes, performance | patch, 0.1.0 to 0.1.1 |
| `feat!`, `fix!` or a `BREAKING CHANGE:` footer | Breaking changes | minor |
| `docs`, `test`, `refactor`, `build`, `ci`, `chore`, `style` | not listed | none |

Changes that only touch `docs/`, `prototypes/` or `website/` never cause a release.

## Releases

1. After each push to `main`, a release pull request is created or updated with the next version and its changelog.
2. Merging it tags the version, builds the Linux packages for amd64 and arm64, and publishes the GitHub release.

### Repository settings

- **Actions > General:** allow GitHub Actions to create and approve pull requests. Without this, no release pull request can be opened.
- **Pages:** choose GitHub Actions as source, and `homegrown.tech` as custom domain. Without this, the website cannot be published.
- **Pull requests:** allow rebase merging only.
- **Code security:** enable private vulnerability reporting.
- **Optional secret `RELEASE_TOKEN`:** a fine-grained token with write access to contents, issues and pull requests. Without it, CI does not start by itself on release pull requests, which blocks them if CI is a required check.
