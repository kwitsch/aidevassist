# GitHub workflows and scripts

- `.github/scripts/changed-plugins.sh` discovers changed plugin directories (`plugins/<name>`); keep it independent of the git-ignored `plugin/` build output.
- Pull requests lint the workspace and build, test and layout-check every plugin. The `go`, `install` and `format` jobs cover the Go module, the install script and formatting; the `install` job also runs the container E2E (`.github/scripts/install-e2e.sh`).
- `pins.yml` checks the pinned tool archives of `install/install.sh` (`.github/scripts/pins.sh`, both architectures) weekly and on pin changes; a red run means upstream drift of a pinned archive. It opens nothing.
- `release-check.yml` first verifies the attestations of all files of a published release (`gh attestation verify`; releases up to `LAST_UNATTESTED` are skipped), then installs it on fresh machines (amd64, arm64) with a real systemd user manager, Claude Code and the plugin from the marketplace (`.github/scripts/release-check.sh`). It runs after every binary release, by hand, and when it changes; it tests what is published, not the pull request.
- `binary-release.yml` attests `dist/*` with `actions/attest` before it creates the release. Every action of this workflow is pinned by commit SHA with a version comment because it runs in the job that can sign. GitHub attestations were chosen over cosign, which would add a second tool and key handling for no gain.
- For changes to a plugin's build inputs, bump that plugin's version in the same PR. Dependabot is exempt from the PR version check; a later version bump releases accumulated build-input changes.
- Release and sync workflows publish a plugin only when both its build inputs and version change. Plugin tags are `<name>-<X.Y.Z>`; binary tags are `v<X.Y.Z>`. Keep tags and versions consistent.
- Plugin publishing is off until the repository variable `PLUGIN_RELEASE` is `true` and the secret `RELEASE_TOKEN` (fine-grained PAT, Contents read/write on `kwitsch/claude-plugins`) exists.
- `changed-plugins` is a required status check on `main`; do not rename it.
- Keep retry handling in the sync workflow so concurrent plugin releases do not lose updates.
