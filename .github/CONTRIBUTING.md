# Contributing to Spndr

Thanks for helping. Bug reports, ideas and pull requests are welcome.

## Reporting a bug

Open an issue and say which version you have (`spndr --version`), your system, and the steps that cause
it. `~/.spndr/daemon.log` is the process log. Remove API keys and `spndr_` tokens before you paste it.

Found a security problem? Please don't open a public issue. See the [security policy](SECURITY.md).

## Working on the code

You need Go 1.26 or newer, Rust 1.85 or newer, Node.js 22 or newer, and pnpm 10.

```bash
make build
make test
make lint
make e2e quickstart
```

The browser tests use Chrome:

```bash
cd e2e
pnpm install
pnpm test
```

`cd web && pnpm build:demo` builds the dashboard with sample data. To work on the dashboard, run `cd web && pnpm dev`.

## Pull requests

- Keep each pull request to one change, and explain what it changes and why.
- Add or update tests for new behaviour.
- Match the style of the code around your change.
- Write commit messages as `type: what changed`, for example `fix: reject a second in-flight request over the daily cap`.
  Types are `feat`, `fix`, `refactor`, `docs`, `test`, `chore`, `perf` and `ci`.

## Licence

Spndr is licensed under the [GNU General Public License v3.0 or later](../LICENSE). By sending a pull
request, you agree that your contribution is released under the same licence.

Everyone taking part is expected to follow the [code of conduct](CODE_OF_CONDUCT.md).
