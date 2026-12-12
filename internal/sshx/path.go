package sshx

// CommonUserPath lists common per-user and system bin directories where tmux,
// herdr, and CLI tools are frequently installed outside a non-interactive SSH
// shell's default PATH.
const CommonUserPath = "$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin"

// LoginShellPathSh collects PATH from the account's login shell so tools
// installed via /etc/profile, ~/.profile, nix, conda, Homebrew, or custom shell
// init scripts are found consistently across capability detection, session
// discovery, and terminal launch.
//
// Must execute under POSIX /bin/sh; contains no single quotes or backslashes so
// it works identically under sh, bash, zsh, dash, and fish.
const LoginShellPathSh = `shbase=$(basename "${SHELL:-/bin/sh}" 2>/dev/null)
lpath=
case "$shbase" in
  bash|zsh|sh|dash|ksh|ash|fish)
    lpath=$("${SHELL:-/bin/sh}" -lc "env" </dev/null 2>/dev/null | sed -n "s/^PATH=//p" | tail -n 1)
    ;;
esac
[ -n "$lpath" ] && PATH="$lpath:$PATH"
`

// LoginPathFallbackSh returns a POSIX sh snippet that prepends CommonUserPath
// to PATH and, only if tool is still not found via command -v, falls back to
// extracting the account's login-shell PATH via LoginShellPathSh. Keeping the
// login-shell invocation as a fallback avoids spawning an extra login shell in
// the common case while guaranteeing detection, discovery, and launch agree on
// PATH for tools installed in custom login-shell locations.
//
// tool must be a fixed literal binary name (e.g. "tmux" or "herdr").
func LoginPathFallbackSh(tool string) string {
	return `PATH="` + CommonUserPath + `:$PATH"
if ! command -v ` + tool + ` >/dev/null 2>&1; then
` + LoginShellPathSh + `fi
`
}
