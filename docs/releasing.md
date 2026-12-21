# How to make a release by hand

A release is: an installer for every platform (Linux `.deb` and `.rpm`, the Windows setup program, the macOS and FreeBSD `.pkg`) and one `SHA256SUMS` file, published as a GitHub release. There are no compressed archives. The Linux packages can be built on any Linux machine; each other installer needs its own system, so the workflow builds them on GitHub's machines. The tag-triggered workflow (`.github/workflows/release.yml`) does most of it too; see "With the workflow" below.

Related pages: [windows-installer.md](windows-installer.md), [linux-install.md](linux-install.md), [architecture/packaging.md](architecture/packaging.md), [code-signing.md](code-signing.md).

## What you need (once)

| Tool | Why | Get it |
|---|---|---|
| Go (version in `go.mod`) and Git | build and tag | https://go.dev/dl/ |
| Git Bash (Windows) or WSL | runs `scripts/release.sh` | comes with Git for Windows |
| nfpm v2.49.0 | the `.deb` and `.rpm` | `go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.0` |
| Inno Setup 6 or 7 | the Windows installer (on Windows) | https://jrsoftware.org/isdl.php |

If `nfpm` is not on `PATH`, set `NFPM=/full/path/to/nfpm`. Without it `scripts/release.sh` stops.

## Before you start

1. Everything is committed and pushed, and the checks pass: `gofmt -l .` (prints nothing), `go vet ./...`, `go test ./...`.
2. Choose the version, for example `0.1.30` (the tag is `v0.1.30`). Version numbers go up; never reuse one.
3. **Licence (only for the first release under the LOTUS Licence):** tag the last Apache-2.0 release first, and fill the `[[...]]` blanks in `LICENSE` (contact, liability, governing law, courts, last Apache version). See [licence-review.md](licence-review.md). A lawyer should read it before you sell anything.
4. The documents are current: README, `docs/`, the generated directive reference (`make docs`; a test fails when it is stale).

## 1. The Linux packages

In Git Bash (or WSL), in the repository folder:

```sh
scripts/release.sh 0.1.30
```

It **deletes `dist/` first**, then builds into it:

- `lotus_0.1.30_{amd64,arm64}.deb` and `lotus-0.1.30-1.{x86_64,aarch64}.rpm` (the script stops with an error when nfpm is missing);
- `SHA256SUMS`.

There are no compressed archives: every platform has an installer. To build only the packages without emptying `dist/`: `scripts/build-packages.sh 0.1.30`.

## 2. The installers for the other systems

Each is built on its own system (the workflow does all of them, see below):

| System | Command | Needs | Result |
|---|---|---|---|
| Windows | `powershell -ExecutionPolicy Bypass -File scripts\build-installer.ps1 -Version 0.1.30` | Inno Setup 6 or 7 | `dist\lotus-0.1.30-windows-amd64-setup.exe` |
| macOS | `sh scripts/build-macos-pkg.sh 0.1.30` | a Mac (`pkgbuild`) | `dist/lotus-0.1.30-arm64.pkg` (not signed) |
| FreeBSD | `sh scripts/build-freebsd-pkg.sh 0.1.30` | FreeBSD (`pkg`) | `dist/lotus-0.1.30.pkg` |

Run step 1 first (it empties `dist/`).

## 3. Make the checksums again

The installers were built after `SHA256SUMS`, so write the file again, in Git Bash:

```sh
cd dist
sha256sum lotus[-_]* > SHA256SUMS
cat SHA256SUMS
```

(The pattern `lotus[-_]*` matches the `.rpm`, the `.deb`, the `.pkg` files and the setup program.)

## 4. Check what you built

- `lotus version` from the installed Windows or Linux program shows `0.1.30`, a commit and a date.
- Install the setup program on a clean Windows machine: the wizard, the service, the admin, an upgrade over an older install. (Never run by Claude; run it yourself.)
- Install the `.deb` or `.rpm` on a machine with real systemd: first install, `systemctl status lotus`, the admin, an upgrade.
- Install the macOS and FreeBSD packages on a real Mac and a real FreeBSD machine (never run by Claude: no such machine).
- `sha256sum -c SHA256SUMS` prints OK for every file.

## 5. Publish on GitHub

**In the browser.** Repository → Releases → *Draft a new release*. Choose *Create new tag* `v0.1.30` on `main`. Attach every file in `dist/` (the packages, the setup program and `SHA256SUMS`). Write the notes (what is new, upgrade notes, what is not tested). Publish.

**With the workflow.** Push the tag:

```sh
git tag v0.1.30
git push origin v0.1.30
```

The workflow runs the tests and builds the installers on four machines at once: the `.deb` and `.rpm` on Linux, the setup program on Windows (with Inno Setup; signed first when SignPath is set up), the macOS `.pkg` on a Mac runner and the FreeBSD `.pkg` in a FreeBSD virtual machine. When all four succeed, a last job writes `SHA256SUMS` and makes a **draft** release with every file. Read the draft and publish it. Nothing is attached by hand.

(`gh` is not installed on the owner's machine; the browser is the simplest way. The GitHub API with `curl` works too.)

## Notes for the release page

- The programs are **not signed** yet. Windows shows "Unknown publisher" and SmartScreen may warn; say so and tell people to compare the SHA-256 with `SHA256SUMS` (`Get-FileHash FILE` on Windows, `sha256sum -c SHA256SUMS --ignore-missing` on Linux).
- Say what was tested. A release page should not claim more than the page [linux-install.md](linux-install.md) and [windows-installer.md](windows-installer.md) say.
- The licence is the LOTUS Licence (source-available, free for personal use and for a business up to 5 sites); earlier versions up to the last Apache release stay Apache-2.0.

## After the release

- Install it yourself from the published files, not from your `dist/` folder.
- Move the version in your notes forward and write anything you found into `CLAUDE.md` or the checklist (`docs/roadmap/1.0-checklist.md`).
- A mistake in a published release is fixed by a new version, not by replacing the files.

## Problems

| Problem | Cause and fix |
|---|---|
| `release.sh` deleted my installer | It starts with `rm -rf dist`. Run it first, then build the other installers. |
| "nfpm was not found" | Install it (above) or set `NFPM=`. |
| `SHA256SUMS` lacks an installer | Redo step 3 after step 2. |
| "Inno Setup (6 or 7) was not found" | Install it, or put the folder with `ISCC.exe` on `PATH`. |
| Version shows `0.0.0-dev` or a long `git describe` string | You passed no version and there is no tag. Pass it: `scripts/release.sh 0.1.30`. |
