#!/bin/sh
# Git pre-push hook: run `make precheck` before pushing to GitHub, so what CI
# would reject fails here first. Install: ln -s ../../scripts/pre-push.sh .git/hooks/pre-push
# (worktrees share the hook). Pushes to other remotes (a build server) are
# not checked; a commit that passed once is not checked again.
remote_url=$2
case "$remote_url" in *github.com*) ;; *) exit 0 ;; esac
sha=$(git rev-parse HEAD)
stamp="$(git rev-parse --git-common-dir)/precheck-ok"
grep -qx "$sha" "$stamp" 2>/dev/null && exit 0
echo "pre-push: make precheck (skip once with git push --no-verify)" >&2
if make -s precheck >&2; then
	echo "$sha" >> "$stamp"
	exit 0
fi
echo "pre-push: make precheck failed; not pushing" >&2
exit 1
