#!/bin/sh
# Git pre-push hook: run `make precheck` before pushing to GitHub, so what CI
# would reject fails here first. Install: ln -s ../../scripts/pre-push.sh .git/hooks/pre-push
# (worktrees share the hook). Pushes to other remotes (a build server) are
# not checked; a commit that passed once is not checked again.
#
# What is checked is each commit being pushed (from the lines git feeds on
# stdin), not whatever HEAD happens to be: precheck runs on the working tree,
# so a commit is checked only when it is HEAD and the tree is clean; pushing
# another commit or a dirty tree stops with a hint. Deletions push nothing and
# pass.
remote_url=$2
case "$remote_url" in *github.com*) ;; *) exit 0 ;; esac
zero=0000000000000000000000000000000000000000
stamp="$(git rev-parse --git-common-dir)/precheck-ok"
head=$(git rev-parse HEAD)
need=""
while read -r _lref lsha _rref _rsha; do
	[ -z "$lsha" ] && continue
	[ "$lsha" = "$zero" ] && continue
	sha=$(git rev-parse -q --verify "$lsha^{commit}") || continue
	grep -qx "$sha" "$stamp" 2>/dev/null && continue
	if [ "$sha" != "$head" ]; then
		echo "pre-push: $sha is not the checked-out commit; check it out (clean tree) and push from there, or git push --no-verify" >&2
		exit 1
	fi
	need=$sha
done
[ -z "$need" ] && exit 0
if ! git diff --quiet HEAD --; then
	echo "pre-push: the working tree has uncommitted changes, so precheck would not test the pushed commit; commit or stash them first" >&2
	exit 1
fi
echo "pre-push: make precheck (skip once with git push --no-verify)" >&2
if make -s precheck >&2; then
	echo "$need" >> "$stamp"
	exit 0
fi
echo "pre-push: make precheck failed; not pushing" >&2
exit 1
