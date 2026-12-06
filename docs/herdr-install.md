**English** | [简体中文](zh-CN/herdr-install.md)

# One-click `herdr` installation

Corral supports optional one-click installation of [herdr](https://github.com/herdrdev/herdr) (Apache-2.0) on target hosts directly from the Corral gateway over SSH/SFTP. Target hosts do **not** need internet access or `root` privileges.

## Source, version, and integrity verification

Corral container images bundle official prebuilt binaries from the [herdr GitHub Releases](https://github.com/herdrdev/herdr/releases/tag/v0.9.5) via `scripts/fetch-herdr.sh` at image build time:

- **Pinned version**: `0.9.5` (Corral requires `herdr >= 0.9.5`)
- **License**: Apache-2.0 (included in `web/public/THIRD-PARTY-NOTICES.txt`)
- **Supported platforms & hardcoded SHA-256 digests**:

| Platform | Official asset URL | Hardcoded SHA-256 |
|---|---|---|
| Linux `amd64` (`x86_64`) | `https://github.com/herdrdev/herdr/releases/download/v0.9.5/herdr-linux-x86_64` | `14d9e8bc8b4a9e0118d77c32266f76d461f09b40342eb23752960bd89f59929d` |
| Linux `arm64` (`aarch64`) | `https://github.com/herdrdev/herdr/releases/download/v0.9.5/herdr-linux-aarch64` | `17d7536f2da50859523680ef279dffcac8e4a235f4e46fe8da6c2ec44141897c` |
| macOS `amd64` (`x86_64`) | `https://github.com/herdrdev/herdr/releases/download/v0.9.5/herdr-macos-x86_64` | `5fb0a908ec7f6745e3e245738b06bfad56c46391c391ab3c0955fbead01f1369` |
| macOS `arm64` (`aarch64`) | `https://github.com/herdrdev/herdr/releases/download/v0.9.5/herdr-macos-aarch64` | `fb77c2232a05a8035421382c894392f4174e4e38a18e48af3dd0290157c3a7e2` |

Every download is verified against its hardcoded SHA-256 digest during build; any mismatch aborts the build.

For local (non-Docker) gateway runs, run `make herdr` to download and verify the binaries into `dist/herdr`, then set `CORRAL_HERDR_DIR=./dist/herdr` (or place the `herdr/` directory next to the `corral` executable).

## Where it installs and what it does

When a host owner initiates installation from Corral:

1. **Pre-install check**: Connects over the host's authenticated SSH connection (hosts using *ask each time* prompt for a one-time password that is never saved or logged), inspects `uname -s`, `uname -m`, `$HOME`, and whether `~/.local/bin/herdr` already exists.
2. **Non-overwrite protection**: If `~/.local/bin/herdr` already exists and was **not** installed by Corral (verified via `~/.local/state/corral/herdr-install.json` and SHA-256 comparison), Corral stops and leaves the user's file untouched unless the user explicitly chooses **Replace**.
3. **Atomic upload and verification**:
   - Uploads the matching platform binary over SFTP to a unique temporary file `~/.local/bin/.herdr.tmp.<nonce>` with mode `0755`.
   - Reads the uploaded file back over SFTP and verifies its SHA-256 digest against the gateway's binary.
   - Runs `<tmp> --version` before placement to verify it executes and meets `>= 0.9.5`.
   - Atomically renames (`mv -f`) the temporary file to `~/.local/bin/herdr` and runs `~/.local/bin/herdr --version` to verify the final binary.
   - Writes ownership metadata to `~/.local/state/corral/herdr-install.json` (`0600`).
   - On any error, temporary files are cleaned up so no partial binary is left behind.
4. **Capability refresh**: Immediately re-probes the host's capabilities so the host's experience tier updates and `herdr` appears in the host open picker.

### Files written on the target host

- `~/.local/bin/herdr` — the `herdr` executable (`0755`)
- `~/.local/state/corral/herdr-install.json` — Corral install metadata (`0600`)

Corral automatically includes `~/.local/bin` in `PATH` when probing and starting `herdr` sessions; you do not need to modify shell rc files for Corral to use it.

### Unsupported platforms and manual installation

If a host's OS or CPU architecture does not have a bundled binary (or cannot be detected), Corral reports that one-click installation is unsupported and provides the manual installation command:

```sh
curl -fsSL https://herdr.dev/install.sh | sh
```

Corral does not auto-install `tmux`; when `tmux` is missing, Corral shows the copyable package manager command matching the host's OS/distribution (for example `sudo apt install tmux`, `sudo dnf install tmux`, `sudo pacman -S tmux`, `sudo apk add tmux`, `sudo zypper install tmux`, or `brew install tmux`).

## How to uninstall

To remove a Corral-installed `herdr` from a target host, stop any running `herdr` sessions you no longer need and remove the two files:

```sh
rm -f ~/.local/bin/herdr ~/.local/state/corral/herdr-install.json
```

If you also want to remove `herdr`'s own runtime data or configuration, check `~/.config/herdr` and `~/.local/share/herdr` (or `$XDG_CONFIG_HOME/herdr` / `$XDG_DATA_HOME/herdr`).
