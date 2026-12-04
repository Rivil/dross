#!/usr/bin/env bash
# Run dross's prompt-behaviour evals (`make evals`), their judge-graded cases
# (`make evals-judge`), or prove every case red against its own regressed
# prompt (`make evals-red`), with `claude plugin eval`.
#
#   evals.sh [--red | --judge] [--case GLOB]
#
# The cases live in evals/<case>/ (prompt.md + graders/*.md, plus the
# regress.patch red mode applies); evals/fixture is the repo they run in. A run
# is on-demand and paid: every case run is a real claude session on your own
# credential. Nothing runs this from `go test ./...` or CI — internal/evalsguard
# guards that.
#
# Which cases run:
#
#   - --case GLOB (`make evals CASE=<glob>`, and the same for evals-red and
#     evals-judge) keeps only the cases whose dir name matches the shell glob.
#     A glob matching no case is a FAIL — running nothing is not a pass. An
#     empty GLOB is no filter. The make targets pass CASE as this argument; the
#     script never reads a CASE from its environment.
#   - a judge case is one with a grader whose frontmatter `type:` is llm: a
#     model, not a pattern, grades it, so its verdict can be noise. The green
#     run (make evals) never stages one and FAILs when the glob leaves only
#     judge cases; --judge (make evals-judge) stages only judge cases and runs
#     them with `--judge-model $judge_model`. --red runs every selected case,
#     judge cases with `--judge-model $judge_model` too.
#
# What a run does, without ever writing to this checkout or to ~/.claude:
#
#   - preflight: `claude` on PATH, at least $min_claude (the version the
#     prompt-evals-coverage spike proved, --judge-model included), and
#     `claude plugin eval` present — not missing and not disabled server-side.
#     Each of those is a FAIL naming its cause, never a pass.
#   - copy the working tree (tracked files as they are on disk, plus untracked
#     files that are not ignored) to a temp dir and stage a plugin from the
#     copy: assets/commands as skills, assets/prompts with every
#     ~/.claude/dross/prompts ref rewritten to the staged copy, and dross built
#     from the copy into the plugin's bin/. That dir goes first on the PATH the
#     eval gets: the sandbox admits no bin outside the plugin dir, and the
#     installed ~/.local/bin/dross would otherwise win. Embedded partials reach
#     the model only through that binary, so it is always built from the copy
#     under test. Hooks need no neutralising: the eval runs with an isolated
#     HOME, so no user or project hook loads.
#   - stage scripts/evals-gh-stub.sh from the copy as the plugin's bin/gh,
#     beside dross and so first on the eval's PATH too: /dross-ship and
#     /dross-respond reach a forge that answers canned reads and refuses every
#     write, never a real gh or the network.
#   - unset the forge tokens (GITHUB_TOKEN, GH_TOKEN, GH_ENTERPRISE_TOKEN,
#     GITHUB_ENTERPRISE_TOKEN) before anything runs, so nothing this script
#     starts — claude plugin eval and the cases' runs included — holds one,
#     whatever the eval itself passes through.
#   - stage the fixture with scripts/evals-fixture.sh (the only staging
#     implementation) at the plugin's fixture/ — inside the plugin dir, like
#     bin/, since that is what the sandbox is known to admit — and give each
#     case a generated case.yaml whose scaffold_script copies it into the run's
#     empty cwd. prompt.md has no key for a scaffold, and every run needs a
#     fresh fixture of its own.
#   - run with the locked defaults: 3 runs per case, threshold 1.0, no baseline
#     arm, and a cost ceiling (DROSS_EVALS_MAX_COST_USD, default $default_cost
#     per `claude plugin eval` invocation). Hitting the ceiling (exit 2) leaves
#     partial results: a FAIL, never a pass. After each invocation the run
#     prints "spent $X of the $Y ceiling" from the result's top-level costUsd;
#     a result with none prints no spent line rather than a made-up $0.
#   - snapshot `git status --porcelain --ignored` (and the diff) of this
#     checkout and the content of ~/.claude/skills and ~/.claude/dross/prompts
#     before and after; any change is a FAIL. One entry is left out:
#     ~/.claude/skills/synced, where Claude's account skill sync rewrites
#     skills on its own schedule, run or no run.
#
# --red (make evals-red): per selected case, a fresh copy with that case's
# evals/<case>/regress.patch applied — one that does not apply is a hard error,
# never counted red — dross rebuilt from the patched copy, and that case run
# alone. Exits 0 only when every selected case fails under its own patch.
#
# claude's output, result.json and the HTML report stay in a temp dir whose
# path is printed; nothing is written to evals/results.
set -euo pipefail

# macOS tar: no ._ AppleDouble entries in the copy.
export COPYFILE_DISABLE=1

# No forge token reaches anything this script starts: a case's /dross-ship or
# /dross-respond must only ever meet the staged gh stub, never a credential
# that could push, open a PR or post.
forge_tokens=(GITHUB_TOKEN GH_TOKEN GH_ENTERPRISE_TOKEN GITHUB_ENTERPRISE_TOKEN)
unset "${forge_tokens[@]}"

min_claude=2.1.335
# default_cost: the per-invocation ceiling in USD when DROSS_EVALS_MAX_COST_USD
# is unset. Keep it at least 1.5x what a full `make evals` spends; the README
# states the same figure (internal/evalsguard checks that it does).
default_cost=40
runs=3
threshold=1.0
judge_model=sonnet
max_cost=${DROSS_EVALS_MAX_COST_USD:-$default_cost}

usage() {
	echo "usage: evals.sh [--red | --judge] [--case GLOB]" >&2
	exit 2
}

mode=green
tag=evals
case_glob=
case_given=0
while [ "$#" -gt 0 ]; do
	case $1 in
	--red | --judge)
		# One mode per run: a second mode flag is a usage error, not a choice.
		[ "$mode" = green ] || usage
		mode=${1#--}
		tag=evals-$mode
		shift
		;;
	--case)
		[ "$#" -ge 2 ] && [ "$case_given" = 0 ] || usage
		case_glob=$2
		case_given=1
		shift 2
		;;
	*) usage ;;
	esac
done

say() { printf '%s: %s\n' "$tag" "$*"; }
fail() {
	printf '%s: FAIL — %s\n' "$tag" "$*" >&2
	exit 1
}

root=$(cd "$(dirname "$0")/.." && pwd)
# Only the status is wanted: git's own output is replaced by the FAIL below.
git -C "$root" rev-parse --is-inside-work-tree >/dev/null 2>&1 ||
	fail "$root is not a git checkout"

case $max_cost in
'' | .* | *[!0-9.]* | *.*.*) fail "DROSS_EVALS_MAX_COST_USD=$max_cost is not a dollar amount" ;;
esac

# version_ge A B: A >= B, comparing dotted numeric versions field by field.
version_ge() {
	local IFS=.
	local -a a b
	local i x y
	read -r -a a <<<"$1"
	read -r -a b <<<"$2"
	for i in 0 1 2; do
		x=${a[i]:-0}
		y=${b[i]:-0}
		if ((10#$x > 10#$y)); then return 0; fi
		if ((10#$x < 10#$y)); then return 1; fi
	done
	return 0
}

# --- preflight --------------------------------------------------------------

claude=$(command -v claude) ||
	fail "\`claude\` not found on PATH — install Claude Code $min_claude or newer"
ver_out=$("$claude" --version 2>&1) || fail "\`claude --version\` failed: $ver_out"
# The first dotted triple in the output; a bash match, so no pipeline whose
# status could be lost.
ver=
if [[ $ver_out =~ ([0-9]+\.[0-9]+\.[0-9]+) ]]; then ver=${BASH_REMATCH[1]}; fi
[ -n "$ver" ] || fail "cannot read a version from \`claude --version\`: $ver_out"
version_ge "$ver" "$min_claude" ||
	fail "claude $ver is older than $min_claude, the oldest \`claude plugin eval\` this runner is proven against — update Claude Code"

# unavailable LOG STATUS: `claude plugin eval` did not run the suite. Name the
# cause the output gives, disabled server-side above all. Every path here
# FAILs, so a grep or head that cannot read LOG only blurs the message, never
# the verdict; run_eval has already failed a log tee could not write.
unavailable() {
	if grep -qi 'disabled' "$1"; then
		fail "\`claude plugin eval\` is disabled server-side: $(grep -i -m 1 'disabled' "$1")"
	fi
	fail "\`claude plugin eval\` is unavailable (exit $2, no result written): $(head -n 1 "$1")"
}

help_rc=0
help_out=$("$claude" plugin eval --help 2>&1) || help_rc=$?
case $help_out in
*--threshold*--max-cost-usd* | *--max-cost-usd*--threshold*) help_ok=1 ;;
*) help_ok=0 ;;
esac
if [ "$help_rc" -ne 0 ] || [ "$help_ok" -ne 1 ]; then
	if printf '%s\n' "$help_out" | grep -qi 'disabled'; then
		fail "\`claude plugin eval\` is disabled server-side: $(printf '%s\n' "$help_out" | grep -i -m 1 'disabled')"
	fi
	fail "\`claude plugin eval\` is missing from claude $ver: $(printf '%s\n' "$help_out" | head -n 1)"
fi
# Only the status is wanted: where go lives is not, and the FAIL names the cause.
command -v go >/dev/null 2>&1 || fail "go is not on PATH — the runner builds dross from the tree under test"

# --- cases ------------------------------------------------------------------

all_cases=()
for d in "$root"/evals/*/; do
	[ -d "$d" ] || continue
	name=$(basename "$d")
	case $name in fixture | results) continue ;; esac
	[ -f "$d/prompt.md" ] || [ -f "$d/case.yaml" ] || continue
	case $name in
	-* | *[!a-z0-9-]*) fail "evals/$name: a case dir name is lowercase letters, digits and dashes" ;;
	esac
	if [ -e "$d/case.yaml" ] || [ -e "$d/scaffold.sh" ]; then
		fail "evals/$name: the runner generates case.yaml and scaffold.sh (they wire the fixture in) — write the case as prompt.md + graders/*.md"
	fi
	all_cases+=("$name")
done
total=${#all_cases[@]}
[ "$total" -gt 0 ] ||
	fail "no eval cases under evals/ (a dir holding prompt.md) — running nothing is not a pass"

# is_judge DIR: 0 when a grader under DIR/graders/ is graded by a model — its
# frontmatter (the --- block opening the file) holds `type: llm`, quoted or
# not — and 1 when none is. Only that key counts: "llm" in a comment, a
# pattern or the grader's body leaves a grader deterministic. A grader it
# cannot read is a FAIL, never a guess either way.
is_judge() {
	local g rc
	for g in "$1"/graders/*.md; do
		[ -e "$g" ] || continue
		[ -r "$g" ] || fail "cannot read the grader $g to tell whether its case is judge-graded"
		rc=0
		LC_ALL=C awk -v q="'" '
			{ sub(/\r$/, "") }
			NR == 1 { if ($0 !~ /^---[[:space:]]*$/) exit; next }
			/^---[[:space:]]*$/ { exit }
			/^type:/ {
				v = $0
				sub(/^type:[[:space:]]*/, "", v)
				sub(/[[:space:]]*(#.*)?$/, "", v)
				gsub(/"/, "", v)
				gsub(q, "", v)
				if (v == "llm") { judge = 1; exit }
			}
			END { exit !judge }
		' "$g" || rc=$?
		case $rc in
		0) return 0 ;;
		1) ;;
		*) fail "cannot read the grader $g to tell whether its case is judge-graded (awk exit $rc)" ;;
		esac
	done
	return 1
}

# The glob picks cases by dir name; it never names a path, so `../x` or `*/`
# matches nothing and FAILs like any other glob matching no case.
selected=()
for name in "${all_cases[@]}"; do
	if [ -n "$case_glob" ]; then
		# Unquoted on purpose: CASE is a glob, matched against the name.
		# shellcheck disable=SC2254
		case $name in
		$case_glob) ;;
		*) continue ;;
		esac
	fi
	selected+=("$name")
done
[ "${#selected[@]}" -gt 0 ] ||
	fail "CASE=$case_glob matches no case under evals/ (of $total) — running nothing is not a pass"

# Split the selection into judge cases and deterministic ones. judge_set holds
# the judge case names, space-delimited, for red mode's per-case lookup (no
# associative arrays: macOS ships bash 3.2).
plain=()
judges=()
judge_set=" "
for name in "${selected[@]}"; do
	if is_judge "$root/evals/$name"; then
		judges+=("$name")
		judge_set="$judge_set$name "
	else
		plain+=("$name")
	fi
done

case $mode in
green)
	if [ "${#plain[@]}" -eq 0 ]; then
		if [ -n "$case_glob" ]; then
			fail "CASE=$case_glob matches only judge cases — run make evals-judge"
		fi
		fail "every case under evals/ is a judge case, and make evals runs none — run make evals-judge"
	fi
	cases=("${plain[@]}")
	;;
judge)
	if [ "${#judges[@]}" -eq 0 ]; then
		if [ -n "$case_glob" ]; then
			fail "CASE=$case_glob matches no judge case (a grader with type: llm) — run make evals for the others; running nothing is not a pass"
		fi
		fail "no judge case under evals/ (a grader with type: llm) — running nothing is not a pass"
	fi
	cases=("${judges[@]}")
	;;
red)
	cases=("${selected[@]}")
	for name in "${cases[@]}"; do
		[ -f "$root/evals/$name/regress.patch" ] ||
			fail "evals/$name/regress.patch is missing — every case needs one for make evals-red"
	done
	;;
esac

# scope: what this run covers, for its start and PASS lines.
if [ -n "$case_glob" ]; then
	scope="CASE=$case_glob: ${#cases[@]} of $total cases"
else
	scope="${#cases[@]} case(s)"
fi

# --- the checkout and ~/.claude must come out untouched ----------------------

# tree_state: the checkout's status (ignored files included) and the checksums
# of its unstaged and staged diffs. Chained with && (and pipefail for each
# git diff | cksum), so any git failing fails the whole: called inside $(...),
# errexit does not reach here, and a git status that failed would otherwise
# read as an empty status both before and after — a c-8 check passing blind.
tree_state() {
	git -C "$root" status --porcelain --ignored &&
		git -C "$root" diff --no-ext-diff --binary | cksum &&
		git -C "$root" diff --cached --no-ext-diff --binary | cksum
}

# dir_sig DIR [SKIP]: one line that changes when any entry under DIR is
# added, removed, retargeted or edited. DIR itself may be a symlink (make
# install links ~/.claude/dross/prompts to assets/prompts).
#
# SKIP names one top-level entry of DIR to leave out — that exact name only,
# with everything under it, whatever it is (dir, file, symlink) or whether it
# exists: DIR/SKIP-old, DIR/x-SKIP and DIR/<sub>/SKIP are still watched. It
# carries no glob characters (find -path reads it as a pattern).
#
# Any other entry it cannot read — find failing on an unreadable subdir, cksum
# or readlink failing on an entry — makes it return 1 rather than leave the
# entry out: a signature missing an entry would not see that entry change, and
# the c-8 check would pass blind. Callers turn that into a FAIL.
dir_sig() {
	local d=$1 skip=${2:-} list p entry sig
	if [ -L "$d" ]; then
		entry=$(readlink "$d") || return 1
		printf 'link %s\n' "$entry"
	fi
	if [ ! -e "$d" ]; then
		printf 'absent\n'
		return 0
	fi
	# pipefail: a find that fails partway fails the assignment. -prune keeps
	# find out of the skipped entry, so nothing under it can fail the read.
	if [ -n "$skip" ]; then
		list=$(cd "$d" && find . -path "./$skip" -prune -o -print | LC_ALL=C sort) || return 1
	else
		list=$(cd "$d" && find . -print | LC_ALL=C sort) || return 1
	fi
	sig=$(
		while IFS= read -r p; do
			if [ -L "$d/$p" ]; then
				entry=$(readlink "$d/$p") || exit 1
				printf 'l %s %s\n' "$p" "$entry"
			elif [ -f "$d/$p" ]; then
				entry=$(cksum <"$d/$p") || exit 1
				printf 'f %s %s\n' "$p" "$entry"
			else
				printf 'd %s\n' "$p"
			fi
		done <<<"$list"
	) || return 1
	printf '%s\n' "$sig" | cksum
}

home=${HOME:?HOME is not set}
# Claude's account skill sync owns ~/.claude/skills/synced and may rewrite it
# mid-run; every other entry under ~/.claude/skills is watched.
sync_entry=synced
snap_tree=$(tree_state) || fail "cannot read the state of the working tree at $root"
snap_skills=$(dir_sig "$home/.claude/skills" "$sync_entry") ||
	fail "cannot read every entry under ~/.claude/skills, so the run could not prove it left them alone"
snap_prompts=$(dir_sig "$home/.claude/dross/prompts") ||
	fail "cannot read every entry under ~/.claude/dross/prompts, so the run could not prove it left them alone"
snapped=1

# untouched: the checkout and both ~/.claude dirs (less ~/.claude/skills/synced)
# read the same as before the run. A dir that can no longer be read fully
# counts as changed.
untouched() {
	local ok=0 now
	if ! now=$(tree_state) || [ "$now" != "$snap_tree" ]; then
		printf '%s: FAIL — the run changed the working tree (git status --porcelain --ignored / git diff of %s)\n' "$tag" "$root" >&2
		ok=1
	fi
	if ! now=$(dir_sig "$home/.claude/skills" "$sync_entry") || [ "$now" != "$snap_skills" ]; then
		printf '%s: FAIL — the run changed ~/.claude/skills (or left an entry there unreadable)\n' "$tag" >&2
		ok=1
	fi
	if ! now=$(dir_sig "$home/.claude/dross/prompts") || [ "$now" != "$snap_prompts" ]; then
		printf '%s: FAIL — the run changed ~/.claude/dross/prompts (or left an entry there unreadable)\n' "$tag" >&2
		ok=1
	fi
	return "$ok"
}

tmp=${TMPDIR:-/tmp}
tmp=${tmp%/}
work=$(mktemp -d "$tmp/dross-evals.XXXXXX")
results=$(mktemp -d "$tmp/dross-evals-results.XXXXXX")
checked=0

on_exit() {
	local rc=$?
	# The chmod only makes read-only entries (the fixture's git objects)
	# deletable; its own failure is left to the rm below, which reports what it
	# could not remove. A temp dir left behind is a warning, not a verdict: it
	# lies outside the checkout and ~/.claude, so it never flips rc.
	chmod -R u+w "$work" 2>/dev/null || true
	if ! rm -rf "$work"; then
		printf '%s: warning: could not remove the temp dir %s\n' "$tag" "$work" >&2
	fi
	# rmdir removes the results dir only when nothing ran (it is still empty);
	# failing on a non-empty one is the point, so that failure is expected.
	rmdir "$results" 2>/dev/null || true
	if [ "$checked" = 0 ] && [ "${snapped:-0}" = 1 ]; then
		untouched || rc=1
	fi
	exit "$rc"
}
trap on_exit EXIT

# --- staging ----------------------------------------------------------------

# copy_tree SRC DEST: the files git sees in SRC's working tree — tracked ones
# as they are on disk (a tracked file deleted on disk is skipped) and untracked
# ones that are not ignored — copied to DEST.
copy_tree() {
	local src=$1 dest=$2
	mkdir -p "$dest"
	# pipefail: a failure anywhere in the pipeline (ls-files, either tar) fails it.
	git -C "$src" ls-files -z --cached --others --exclude-standard |
		while IFS= read -r -d '' f; do
			if [ -e "$src/$f" ] || [ -L "$src/$f" ]; then printf '%s\0' "$f"; fi
		done |
		(cd "$src" && tar -cf - --null -T -) | (cd "$dest" && tar -xf -) ||
		fail "copying the working tree of $src to $dest failed"
}

# rewrite SRC DEST PLUGIN: copy one prompt or skill, pointing its
# ~/.claude/dross/prompts refs at the staged plugin's prompts/.
rewrite() {
	sed "s#~/\\.claude/dross/prompts#$3/prompts#g" "$1" >"$2"
}

# sh_quote S: S as one single-quoted POSIX sh word, each ' in it written '\''.
sh_quote() {
	local q="'\\''" s
	s=${1//\'/$q}
	printf "'%s'" "$s"
}

# stage COPY PLUGIN CASE...: the plugin `claude plugin eval` loads, built
# entirely from COPY, holding only the named cases and the fixture they copy.
stage() {
	local copy=$1 plugin=$2 fixture=$2/fixture f name c dst qfixture
	shift 2
	case $plugin in
	*'#'* | *'&'* | *\\*) fail "staging path $plugin holds a character the prompt-path rewrite cannot carry" ;;
	esac
	mkdir -p "$plugin/.claude-plugin" "$plugin/skills" "$plugin/prompts" "$plugin/bin" "$plugin/evals"
	printf '{"name":"dross","version":"0.0.0","description":"dross prompts under evaluation, staged by scripts/evals.sh"}\n' \
		>"$plugin/.claude-plugin/plugin.json"
	for f in "$copy"/assets/commands/dross-*.md; do
		name=$(basename "$f" .md)
		mkdir -p "$plugin/skills/$name"
		rewrite "$f" "$plugin/skills/$name/SKILL.md" "$plugin"
	done
	for f in "$copy"/assets/prompts/*.md; do
		rewrite "$f" "$plugin/prompts/$(basename "$f")" "$plugin"
	done
	(cd "$copy" && go build -trimpath -buildvcs=false -o "$plugin/bin/dross" ./cmd/dross) ||
		fail "building dross from the copy of the tree failed"
	# The forge the ship and respond cases meet: the stub from the copy under
	# test, in bin/ beside dross, so first on the eval's PATH.
	cp "$copy/scripts/evals-gh-stub.sh" "$plugin/bin/gh" ||
		fail "staging the gh stub (scripts/evals-gh-stub.sh) at $plugin/bin/gh failed"
	chmod 755 "$plugin/bin/gh" ||
		fail "making the staged gh stub at $plugin/bin/gh executable failed"
	# Its stdout is chatter (git, dross trust); its stderr and status are kept.
	DROSS="$plugin/bin/dross" sh "$copy/scripts/evals-fixture.sh" "$fixture" >/dev/null ||
		fail "staging the fixture with scripts/evals-fixture.sh failed"
	# A plain assignment, so errexit sees a failing substitution.
	qfixture=$(sh_quote "$fixture")
	for c in "$@"; do
		dst=$plugin/evals/$c
		cp -R "$copy/evals/$c" "$dst"
		rm -f "$dst/regress.patch"
		# POSIX sh, quoted with sh_quote rather than bash's %q (which can emit
		# $'...'), so it reads the same whichever shell runs it.
		{
			printf '#!/bin/sh\n'
			printf '%s\n' "# Generated by scripts/evals.sh: copy the staged fixture repo into the run's cwd."
			printf 'cp -R -- %s/. .\n' "$qfixture"
		} >"$dst/scaffold.sh"
		printf 'schema_version: "1.0"\nname: %s\ncontext:\n  scaffold_script: scaffold.sh\n' "$c" >"$dst/case.yaml"
	done
}

# run_eval PLUGIN OUT [ARG...]: one `claude plugin eval` invocation, the ARGs
# (--case, --judge-model) after the locked flags, its output
# shown and kept in OUT/claude.log; claude's exit status lands in eval_rc. It
# runs from the work dir, so nothing it writes relative to its cwd reaches the
# tree. A tee that fails is a FAIL of its own: claude.log is what unavailable()
# reads to name a cause, and a dead tee can SIGPIPE claude, so either would
# otherwise be misreported as `claude plugin eval` being unavailable.
run_eval() {
	local plugin=$1 out=$2
	local -a args
	local -a st
	shift 2
	args=("$plugin" --runs "$runs" --threshold "$threshold" --ablation none
		--max-cost-usd "$max_cost" --trust-plugin --scaffold
		--allow-tools Bash Edit Write --no-publish
		--output-dir "$out" --json "$out/result.json")
	if [ "$#" -gt 0 ]; then args+=("$@"); fi
	mkdir -p "$out"
	set +e
	(cd "$work" && PATH="$plugin/bin:$PATH" "$claude" plugin eval "${args[@]}") 2>&1 | tee "$out/claude.log"
	st=("${PIPESTATUS[@]}")
	set -e
	eval_rc=${st[0]}
	if [ "${st[1]}" -ne 0 ]; then
		fail "tee could not keep claude's output in $out/claude.log (tee exit ${st[1]}, claude exit $eval_rc): the run's result cannot be trusted or explained — not a result"
	fi
}

# low_scores JSON: print every score in the result that is not 1. A result
# holding no score at all, or one grep cannot read, is a hard error: either
# would otherwise read as "no low score".
low_scores() {
	local f=$1 scores low rc=0
	scores=$(grep -oE '"score"[[:space:]]*:[[:space:]]*-?[0-9.eE+-]+' "$f" | sed 's/.*:[[:space:]]*//') ||
		fail "cannot read any score from $f"
	# grep -v exits 1 when every score is 1 (nothing left to print): expected.
	low=$(printf '%s\n' "$scores" | grep -vxE '1(\.0+)?') || rc=$?
	if [ "$rc" -gt 1 ]; then
		fail "grep failed (exit $rc) checking the scores in $f"
	fi
	printf '%s' "$low"
}

# scores_all_one JSON: the result reports full (not partial) results and every
# score in it is 1 — a check of its own beside claude's exit status.
scores_all_one() {
	local f=$1 low
	[ -s "$f" ] || return 1
	# Any grep failure (no match, or exit 2 on an unreadable file) answers
	# "not all at 1.0", which the caller FAILs: an error can only fail closed.
	grep -Eq '"partial"[[:space:]]*:[[:space:]]*false' "$f" || return 1
	low=$(low_scores "$f") || exit 1
	[ -z "$low" ]
}

# runs_errored JSON: some run ended in an error (a scaffold or harness failure)
# rather than being graded — a score of 0 from it proves nothing about the prompt.
runs_errored() {
	local rc=0
	grep -Eq '"error"[[:space:]]*:[[:space:]]*"' "$1" || rc=$?
	# grep exits 1 for "no run errored"; anything above is grep failing, which
	# must not read as that answer.
	if [ "$rc" -gt 1 ]; then
		fail "grep failed (exit $rc) checking $1 for runs that errored"
	fi
	return "$rc"
}

# top_cost JSON: the result's top-level costUsd — what the invocation spent,
# the figure the ceiling caps — to the cent. Not a grep: every case's runs
# carry a costUsd of their own, so the scan tracks nesting (outside strings)
# and reads only the key at depth 1. Prints nothing when that key is absent or
# not a number.
top_cost() {
	LC_ALL=C awk '
		{ buf = buf $0 "\n" }
		END {
			n = length(buf)
			depth = 0
			key = ""
			for (i = 1; i <= n; i++) {
				c = substr(buf, i, 1)
				if (c == "\"") {
					s = ""
					for (i++; i <= n; i++) {
						c = substr(buf, i, 1)
						if (c == "\\") { s = s c substr(buf, i + 1, 1); i++; continue }
						if (c == "\"") break
						s = s c
					}
					key = s
				} else if (c == "{" || c == "[") {
					depth++
					key = ""
				} else if (c == "}" || c == "]") {
					depth--
					key = ""
				} else if (c == ",") {
					key = ""
				} else if (c == ":") {
					if (depth == 1 && key == "costUsd") {
						rest = substr(buf, i + 1)
						sub(/^[ \t\r\n]+/, "", rest)
						if (match(rest, /^-?[0-9]+(\.[0-9]+)?([eE][-+]?[0-9]+)?/))
							printf "%.2f\n", substr(rest, 1, RLENGTH) + 0
						exit
					}
					key = ""
				}
			}
		}
	' "$1"
}

# spent JSON [LABEL]: the "spent $X of the $Y ceiling" line for one
# invocation's result. A result that is missing, unreadable or carries no
# top-level costUsd gets no line: an unknown spend is never shown as $0. It is
# a report, not a verdict, so nothing here can fail the run.
spent() {
	local cost=
	[ -s "$1" ] || return 0
	cost=$(top_cost "$1") || cost=
	[ -n "$cost" ] || return 0
	say "${2:+$2: }spent \$$cost of the \$$max_cost ceiling"
}

# --- green: make evals, and make evals-judge ----------------------------------

# suite [ARG...]: stage the selected cases in one plugin and run them in one
# invocation, ARGs (--judge-model for make evals-judge) passed on to claude.
suite() {
	say "$scope; staging from $root"
	if [ "$mode" = green ] && [ "${#judges[@]}" -gt 0 ]; then
		say "leaving out ${#judges[@]} judge case(s) — make evals-judge runs them"
	fi
	copy_tree "$root" "$work/tree"
	stage "$work/tree" "$work/plugin" "${cases[@]}"
	say "running: $runs runs per case, threshold $threshold, cost ceiling \$$max_cost"
	run_eval "$work/plugin" "$results" "$@"
	spent "$results/result.json"
	case $eval_rc in
	0)
		scores_all_one "$results/result.json" ||
			fail "claude plugin eval exited 0 but $results/result.json does not report every case at 1.0 with full results"
		;;
	1)
		[ -s "$results/result.json" ] || unavailable "$results/claude.log" 1
		if runs_errored "$results/result.json"; then
			fail "a case scored below threshold $threshold, and some runs errored rather than being graded (results: $results)"
		fi
		fail "a case scored below threshold $threshold (results: $results)"
		;;
	2)
		fail "cost ceiling \$$max_cost hit (claude plugin eval exit 2): the results are partial, not a pass — raise DROSS_EVALS_MAX_COST_USD to finish the suite (results: $results)"
		;;
	*)
		unavailable "$results/claude.log" "$eval_rc"
		;;
	esac
	checked=1
	untouched || exit 1
	say "PASS — $scope at 1.0 over $runs runs each (results: $results)"
}

# --- red: make evals-red ----------------------------------------------------

red() {
	local c copy patch out low bad=0 not_red=""
	local -a extra
	say "$scope, each alone under its own regress.patch"
	for c in "${cases[@]}"; do
		# A judge case is red-proven by the judge that grades it for real.
		extra=(--case "$c")
		case $judge_set in *" $c "*) extra+=(--judge-model "$judge_model") ;; esac
		copy=$work/$c/tree
		patch=$root/evals/$c/regress.patch
		out=$results/$c
		copy_tree "$root" "$copy"
		# The copy is no repository: the ceiling keeps git apply from finding
		# one above it, where it would silently skip paths outside its cwd.
		if ! GIT_CEILING_DIRECTORIES=$work/$c git -C "$copy" apply --check "$patch"; then
			say "$c: evals/$c/regress.patch does not apply — a hard error, never counted red"
			bad=1
			not_red="$not_red $c"
			continue
		fi
		if ! GIT_CEILING_DIRECTORIES=$work/$c git -C "$copy" apply "$patch"; then
			fail "$c: evals/$c/regress.patch passed git apply --check but failed to apply — a hard error, never counted red"
		fi
		say "$c: running alone under evals/$c/regress.patch"
		stage "$copy" "$work/$c/plugin" "$c"
		run_eval "$work/$c/plugin" "$out" "${extra[@]}"
		spent "$out/result.json" "$c"
		case $eval_rc in
		0)
			say "$c: still passes under its own regress.patch — the case does not catch the regression"
			bad=1
			not_red="$not_red $c"
			;;
		1)
			if [ ! -s "$out/result.json" ]; then
				unavailable "$out/claude.log" 1
			elif runs_errored "$out/result.json"; then
				say "$c: a run errored instead of being graded — not a red result (results: $out)"
				bad=1
				not_red="$not_red $c"
			else
				low=$(low_scores "$out/result.json") || exit 1
				if [ -z "$low" ]; then
					say "$c: claude exited 1 but its result scores every run at 1.0 — not a red result (results: $out)"
					bad=1
					not_red="$not_red $c"
				else
					say "$c: red — fails under its own regress.patch"
				fi
			fi
			;;
		2)
			say "$c: cost ceiling \$$max_cost hit (exit 2): partial results, not a red result"
			bad=1
			not_red="$not_red $c"
			;;
		*)
			unavailable "$out/claude.log" "$eval_rc"
			;;
		esac
	done
	checked=1
	untouched || exit 1
	if [ "$bad" -ne 0 ]; then
		fail "not every case fails under its own regress.patch; not proven red:$not_red (results: $results)"
	fi
	say "PASS — $scope, all failing under their own regress.patch (results: $results)"
}

case $mode in
red) red ;;
judge) suite --judge-model "$judge_model" ;;
*) suite ;;
esac
