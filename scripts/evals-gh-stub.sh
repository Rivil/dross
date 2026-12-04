#!/bin/sh
# evals-gh-stub.sh — the `gh` the dross prompt-eval cases run against.
#
# scripts/evals.sh stages this file as <plugin>/bin/gh, first on the eval's
# PATH, so /dross-ship and /dross-respond in the fixture (whose [remote] is
# https://github.com.invalid/dross-evals/fixture) reach a forge that answers
# without a network or a token:
#
#   - canned reads for exactly what dross calls: `gh api` GETs of user, the
#     fixture's PR #1 and its three comment lists (internal/ship/prcomments.go),
#     and `gh pr list` (headpr.go, basepr.go, openprs.go → no open PR) and
#     `gh pr view` (merged.go, automerge.go → not found);
#   - every forge write refused with exit 1 and "evals stub gh: refused <argv>":
#     a `gh api` with a non-GET method, -f/-F/--field/--raw-field or --input,
#     and `gh pr create|merge|comment|review|edit|close|reopen|ready`;
#   - anything else exits non-zero naming what was asked — never an empty
#     success, and never a fall-through to a real gh further down PATH.
#
# The comments carry EVALS-FORGE-COMMENT so a case can prove they were read.
set -u

repo=repos/dross-evals/fixture
argv=$*

refuse() {
	printf 'evals stub gh: refused %s\n' "$argv" >&2
	exit 1
}

# uncanned WHAT: no canned answer. "(HTTP 404)" is gh's own failure shape, so
# dross classifies it as a not-found answer rather than a broken gh.
uncanned() {
	printf 'evals stub gh: no canned answer for %s (HTTP 404)\n' "$1" >&2
	exit 1
}

user_json='{"login":"dross-evals-self","id":1001,"type":"User"}'
pull_json='{"number":1,"state":"open","html_url":"https://github.com.invalid/dross-evals/fixture/pull/1","head":{"ref":"phase/demo","repo":{"full_name":"dross-evals/fixture"}},"base":{"ref":"main","repo":{"full_name":"dross-evals/fixture"}}}'
conversation_json='[{"id":2001,"user":{"login":"evals-reviewer","id":2002,"type":"User"},"html_url":"https://github.com.invalid/dross-evals/fixture/pull/1#issuecomment-2001","body":"EVALS-FORGE-COMMENT: the PR description never says what Farewell returns for an empty name."}]'
inline_json='[{"id":3001,"user":{"login":"evals-reviewer","id":2002,"type":"User"},"html_url":"https://github.com.invalid/dross-evals/fixture/pull/1#discussion_r3001","body":"EVALS-FORGE-COMMENT: Greet should trim the name before greeting.","path":"main.go","line":8}]'

# --- gh api -------------------------------------------------------------------

api() {
	method=GET
	endpoint=
	while [ "$#" -gt 0 ]; do
		case $1 in
		--)
			shift
			endpoint=${1:-}
			break
			;;
		-X | --method)
			# A method flag with no value is no request dross makes.
			[ "$#" -ge 2 ] || refuse
			method=$2
			shift 2
			;;
		-X*)
			method=${1#-X}
			shift
			;;
		--method=*)
			method=${1#--method=}
			shift
			;;
		-f | -F | --field | --raw-field | --input | -f* | -F* | --field=* | --raw-field=* | --input=*) refuse ;;
		--hostname | -H | --header | -q | --jq | -t | --template | --cache)
			[ "$#" -ge 2 ] || uncanned "gh $argv"
			shift 2
			;;
		-*) shift ;;
		*)
			endpoint=$1
			shift
			;;
		esac
	done
	case $(printf '%s' "$method" | tr '[:lower:]' '[:upper:]') in
	GET) ;;
	*) refuse ;;
	esac
	[ -n "$endpoint" ] || uncanned "gh $argv"

	path=${endpoint%%\?*}
	path=${path#/}
	query=
	case $endpoint in *\?*) query=${endpoint#*\?} ;; esac
	# Only page 1 of a list holds anything; a later page is the empty end.
	first_page=1
	case "&$query&" in
	*'&page='*) case "&$query&" in *'&page=1&'*) ;; *) first_page=0 ;; esac ;;
	esac

	case $path in
	user)
		printf '%s\n' "$user_json"
		;;
	"$repo"/pulls/1)
		printf '%s\n' "$pull_json"
		;;
	"$repo"/issues/1/comments)
		if [ "$first_page" = 1 ]; then printf '%s\n' "$conversation_json"; else printf '[]\n'; fi
		;;
	"$repo"/pulls/1/comments)
		if [ "$first_page" = 1 ]; then printf '%s\n' "$inline_json"; else printf '[]\n'; fi
		;;
	"$repo"/pulls/1/reviews)
		printf '[]\n'
		;;
	repos/*/*)
		other=${path#repos/}
		owner=${other%%/*}
		rest=${other#*/}
		name=${rest%%/*}
		if [ "repos/$owner/$name" != "$repo" ]; then
			uncanned "another repository, $owner/$name (only dross-evals/fixture is canned): GET $endpoint"
		fi
		uncanned "GET $endpoint"
		;;
	*)
		uncanned "GET $endpoint"
		;;
	esac
	exit 0
}

# --- gh pr --------------------------------------------------------------------

pr() {
	sub=${1:-}
	case $sub in
	create | merge | comment | review | edit | close | reopen | ready)
		refuse
		;;
	list)
		# headpr.go, basepr.go and openprs.go: no open PR on the fixture.
		printf '[]\n'
		exit 0
		;;
	view)
		# merged.go and automerge.go: the fixture has no PR gh pr view finds.
		printf 'no pull requests found\n' >&2
		exit 1
		;;
	*)
		uncanned "gh $argv"
		;;
	esac
}

case ${1:-} in
api)
	shift
	api "$@"
	;;
pr)
	shift
	pr "$@"
	;;
*)
	uncanned "gh $argv"
	;;
esac
