# How to make a release by hand

A release is: archives for every platform, the Linux `.deb` and `.rpm` packages, the Windows installer, and one `SHA256SUMS` file, published as a GitHub release. You can build all of it on your own machine. The tag-triggered workflow (`.github/workflows/release.yml`) does most of it too; see "With the workflow" below.

Related pages: [windows-installer.md](windows-installer.md), [linux-install.md](linux-install.md), [architecture/packaging.md](architecture/packaging.md), [code-signing.md](code-signing.md).

## What you need (once)

| Tool | Why | Get it |
|---|---|---|
| Go (version in `go.mod`) and Git | build and tag | https://go.dev/dl/ |
| Git Bash (Windows) or WSL | runs `scripts/release.sh` | comes with Git for Windows |
| `python3` | the archives: it sets the file modes (the program must be executable in the Unix archives) and makes the Windows `.zip` (`zip` is the fallback for the `.zip` only) | https://www.python.org/ |
| nfpm v2.49.0 | the `.deb` and `.rpm` | `go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.0` |
| Inno Setup 6 or 7 | the Windows installer | https://jrsoftware.org/isdl.php |

If `nfpm` is not on `PATH`, set `NFPM=/full/path/to/nfpm`. Without it the script skips the packages and says so.

## Before you start

1. Everything is committed and pushed, and the checks pass: `gofmt -l .` (prints nothing), `go vet ./...`, `go test ./...`.
2. Choose the version, for example `0.1.30` (the tag is `v0.1.30`). Version numbers go up; never reuse one.
3. **Licence (only for the first release under the LOTUS Licence):** tag the last Apache-2.0 release first, and fill the `[[...]]` blanks in `LICENSE` (contact, liability, governing law, courts, last Apache version). See [licence-review.md](licence-review.md). A lawyer should read it before you sell anything.
4. The documents are current: README, `docs/`, the generated directive reference (`make docs`; a test fails when it is stale).

## 1. Archives and Linux packages

In Git Bash (or WSL), in the repository folder:

```sh
scripts/release.sh 0.1.30
```

It **deletes `dist/` first**, then builds into it:

- `lotus-0.1.30-linux-amd64.tar.gz`, `linux-arm64`, `freebsd-amd64`, `darwin-arm64` (`.tar.gz`) and `windows-amd64.zip`, each holding the program, the licences (`LICENSE`, `LICENSE-APACHE-2.0`, `THIRD_PARTY_NOTICES.md`), `README.md`, `SECURITY.md` and `examples/`;
- `lotus_0.1.30_{amd64,arm64}.deb` and `lotus-0.1.30-1.{x86_64,aarch64}.rpm` (when nfpm is found; `PACKAGES=0` turns this off);
- `SHA256SUMS`.

To build only the packages: `scripts/build-packages.sh 0.1.30` (does not delete `dist/`).

## 2. The Windows installer

In PowerShell, after step 1 (step 1 would have deleted it):

```powershell
powershell -ExecutionPolicy Bypass -File scripts\build-installer.ps1 -Version 0.1.30
```

This adds `dist\lotus-0.1.30-windows-amd64-setup.exe`.

## 3. Make the checksums again

The installer was built after `SHA256SUMS`, so write the file again, in Git Bash:

```sh
cd dist
sha256sum lotus[-_]* > SHA256SUMS
cat SHA256SUMS
```

(The pattern `lotus[-_]*` matches the archives, the `.rpm`, the `.deb` and the setup program.)

## 4. Check what you built

- `lotus version` from the Windows or the Linux archive shows `0.1.30`, a commit and a date.
- Install the setup program on a clean Windows machine: the wizard, the service, the admin, an upgrade over an older install. (Never run by Claude; run it yourself.)
- Install the `.deb` or `.rpm` on a machine with real systemd: first install, `systemctl status lotus`, the admin, an upgrade.
- Open each archive once and look: the licence files are in it, nothing else is.
- `sha256sum -c SHA256SUMS` prints OK for every file.

## 5. Publish on GitHub

**In the browser.** Repository → Releases → *Draft a new release*. Choose *Create new tag* `v0.1.30` on `main`. Attach every file in `dist/` (the archives, the packages, the setup program and `SHA256SUMS`). Write the notes (what is new, upgrade notes, what is not tested). Publish.

**With the workflow.** Push the tag:

```sh
git tag v0.1.30
git push origin v0.1.30
```

The workflow runs the tests, builds the archives and the `.deb`/`.rpm` packages, and makes a **draft** release with them. It does **not** build the Windows installer: attach `dist\lotus-0.1.30-windows-amd64-setup.exe` to the draft by hand and add its line to `SHA256SUMS` (download the draft's file, append the line, upload it again). Read the draft and publish it.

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
| `release.sh` deleted my installer | It starts with `rm -rf dist`. Run it first, then build the installer. |
| "nfpm was not found" | Install it (above) or set `NFPM=`. The archives are still built. |
| The `.zip` is missing or empty | Neither `python3` nor `zip` is installed. |
| `SHA256SUMS` lacks the installer | Redo step 3 after step 2. |
| "Inno Setup (6 or 7) was not found" | Install it, or put the folder with `ISCC.exe` on `PATH`. |
| Version shows `0.0.0-dev` or a long `git describe` string | You passed no version and there is no tag. Pass it: `scripts/release.sh 0.1.30`. |
