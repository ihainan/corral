package sshx

// CommonUserPath lists common per-user and system bin directories where tmux,
// herdr, and CLI tools are frequently installed outside a non-interactive SSH
// shell's default PATH.
const CommonUserPath = "$HOME/.local/bin:$HOME/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/usr/local/bin"

// LoginShellPathSh collects PATH from the account's login shell wrapped in
// unique begin/end markers so login banners and exit hooks cannot corrupt
// parsing, and constructs one deterministic PATH lookup order shared by
// capability probing, session listing, pre-attach verification, and tmux/herdr
// launch. When the markers are absent (unsupported shell or login-shell error),
// it falls back to prepending CommonUserPath to PATH.
//
// Must execute under POSIX /bin/sh; contains no single quotes or backslashes so
// it works identically under sh, bash, zsh, dash, and fish.
const LoginShellPathSh = `shbase=${SHELL:-/bin/sh}
shbase=${shbase##*/}
cpath_b="__CORRAL_PATH_BEGIN_7f3c9a__"
cpath_e="__CORRAL_PATH_END_7f3c9a__"
lpath=
case "$shbase" in
  bash|zsh|sh|dash|ksh|ash)
    lpath=$("${SHELL:-/bin/sh}" -lc "set -f; IFS=; echo; echo $cpath_b; printf %s $""PATH; echo; echo $cpath_e" </dev/null 2>/dev/null | { cpath_in=0; cpath_val=; while IFS= read -r cpath_line; do if [ "$cpath_line" = "$cpath_b" ]; then cpath_in=1; cpath_val=; elif [ "$cpath_line" = "$cpath_e" ]; then if [ "$cpath_in" = 1 ]; then printf "%s" "$cpath_val"; break; fi; elif [ "$cpath_in" = 1 ]; then cpath_val="$cpath_line"; fi; done; })
    ;;
  fish)
    lpath=$("${SHELL:-/bin/sh}" -lc "echo; echo $cpath_b; env; echo $cpath_e" </dev/null 2>/dev/null | { cpath_in=0; cpath_val=; while IFS= read -r cpath_line; do if [ "$cpath_line" = "$cpath_b" ]; then cpath_in=1; cpath_val=; elif [ "$cpath_line" = "$cpath_e" ]; then if [ "$cpath_in" = 1 ]; then printf "%s" "$cpath_val"; break; fi; elif [ "$cpath_in" = 1 ]; then case "$cpath_line" in PATH=*) cpath_val=${cpath_line#PATH=} ;; esac; fi; done; })
    ;;
esac
if [ -n "$lpath" ]; then
  PATH="` + CommonUserPath + `:$lpath:$PATH"
else
  PATH="` + CommonUserPath + `:$PATH"
fi
`

// LoginPathFallbackSh returns LoginShellPathSh so capability probing, session
// listing, pre-attach verification, and tmux/herdr launch all use the exact
// same login-shell PATH resolution and lookup order.
func LoginPathFallbackSh(_ string) string {
	return LoginShellPathSh
}
