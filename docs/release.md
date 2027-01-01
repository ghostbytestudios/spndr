# Release

Nothing in this repository publishes a release by itself. The owner does these steps.

## Make a release

1. Set the version in `internal/core/base.go`, `engine/Cargo.toml`, `web/package.json`, and `CHANGELOG.md`.
2. Merge to `main` and wait until CI passes.
3. Push a tag, for example `v2.0.0`.

The **Release** workflow builds `spndr` and `spndr-engine` for Linux, macOS, and Windows. It makes a **draft** release with the archives and
`SHA256SUMS`. Examine the draft and publish it by hand.

You can also start the workflow by hand. Then it builds the archives and makes no release.

## Signatures

The programs are not signed. macOS and Windows show a warning when a person opens a downloaded program that has no signature. To prevent this, the
owner needs an Apple Developer account and a Windows code-signing certificate. Put their keys in the secrets of the repository, not in the files.

## Homebrew

`packaging/homebrew/spndr.rb` is a draft. Put the address and the checksum of each archive in it after the release. Then
publish it in a tap.

## GitHub Pages

`.github/workflows/pages.yml` builds the dashboard with sample data on `main`. It has no daemon and no keys. It deploys
only when GitHub Pages is on and its source is GitHub Actions. The owner sets this in the settings of the repository.
