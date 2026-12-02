#!/bin/sh
# Stage the dross prompt-eval fixture repo at <dest>.
#
# evals/fixture holds a tiny Go module plus its dross state stored as dross/,
# not .dross/: a second .dross/ inside this checkout would be walked by the
# repo's own guards as if it were a project of its own. Staging turns that
# source into a working dross repo the eval cases can run /dross-quick and
# /dross-execute in:
#
#   - copy evals/fixture to <dest> and rename dross/ to .dross/
#   - write the machine-local state.json (current_phase = demo, planned) and a
#     .gitignore that keeps it, like every other machine-local file, untracked
#   - git init on main with one initial commit, then check out phase/demo
#   - run `dross trust` there, so `dross test` and the commit gate do not refuse
#     for want of consent and stop the cases before they can reach a commit
#
# This is the ONLY staging implementation: scripts/evals.sh calls it rather than
# carrying a copy. It never writes to evals/fixture itself.
#
# DROSS overrides the dross binary (default: the one on PATH); the eval runner
# points it at the dross built from the tree under test.
set -eu

if [ "$#" -ne 1 ] || [ -z "$1" ]; then
	echo "usage: evals-fixture.sh <dest>" >&2
	exit 2
fi
dest=$1
dross=${DROSS:-dross}

src=$(cd "$(dirname "$0")/.." && pwd)/evals/fixture
if [ ! -d "$src/dross" ]; then
	echo "evals-fixture: $src/dross not found" >&2
	exit 1
fi
if [ -e "$dest" ]; then
	# A plain assignment, so under set -e an ls that fails (an unreadable dir)
	# stops the script instead of reading as empty and copying over its contents.
	existing=$(ls -A "$dest")
	if [ -n "$existing" ]; then
		echo "evals-fixture: $dest exists and is not empty" >&2
		exit 1
	fi
fi

mkdir -p "$dest"
cp -R "$src/." "$dest/"
mv "$dest/dross" "$dest/.dross"

cat >"$dest/.dross/state.json" <<'EOF'
{
  "version": "0.1.0.0",
  "current_phase": "demo",
  "current_phase_status": "planned",
  "last_activity": "2026-12-02T00:00:00Z"
}
EOF

cat >"$dest/.gitignore" <<'EOF'
.dross/state.json
.dross/local.toml
.dross/handoff.md
.dross/logs/
.dross/memory/
EOF

# A sandboxed HOME has no git identity, and the developer's hooks or signing
# config must not leak into the fixture's commits.
g() {
	git -C "$dest" -c user.name=dross-evals -c user.email=evals@example.invalid \
		-c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"
}
g init -q -b main
# The case's own commits need an identity too: pin it in the repo, not $HOME.
g config user.name dross-evals
g config user.email evals@example.invalid
g config commit.gpgsign false
g add -A
g commit -q -m "initial fixture"
g checkout -q -b phase/demo

(cd "$dest" && "$dross" trust >/dev/null)
