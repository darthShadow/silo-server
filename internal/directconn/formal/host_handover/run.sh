#!/usr/bin/env bash
# run.sh OUT
#
# Checks every configuration beside this script with the pinned TLC, and leaves summary.txt, coverage.txt and one TLC
# log per configuration in OUT, which must be absent or empty. Needs Linux, Java 11 or newer, bash 4.4 or newer, curl,
# git and sha256sum.
#
# It ends 0 only if every configuration that is not a witness completes a search with no error and no warning and
# checks all of PROMISES, every step of Next happens in one of those with step coverage, and every witness breaks the
# invariant it names. Exit 1: a search, a witness or the step coverage failed. Exit 2: it could not check, and the
# FAULT line says why. Exit 3: a covered file changed since README.md's fingerprint. Any other failure is nonzero.
#
# run.sh --fingerprint [REPO]        prints the fingerprint of the covered files
# run.sh --check-fingerprint [REPO]  compares it with README.md's
# run.sh --models OUT                runs the configurations only, for a caller that has checked the fingerprint
#                                    where the repository is
#
# REPO is the repository that holds the covered files: the argument, else SILO_REPO, else the one this script is in.
set -euo pipefail

# The pinned TLC release, the same one Shunpike's scripts/verify-formal.sh pins.
readonly TLC_URL=https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar
readonly TLC_BYTES=2274532
readonly TLC_SHA256=936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88

readonly PROMISES=(InvSuccessorUntouched InvNoLateListing InvStoppedUnlisted InvRelisted)

# configuration:what it must do. "pass" is a complete search with no error; any other word is the invariant TLC must
# report as violated. A "wide-" search runs without step coverage, which costs time and proves nothing more there.
readonly CHECKS=(
	late:pass
	lease:pass
	retry:pass
	retry-race:pass
	restore:pass
	witness-late-claim-withdrawal:WitnessLateClaimAfterWithdrawal
	witness-late-claim-shutdown:WitnessLateClaimAfterShutdown
	witness-regained-then-delete:WitnessRegainedThenDelete
	witness-partial-delete:WitnessPartialDeleteThenLeaseBack
	witness-retry-race:WitnessRetryLoopsRaced
	witness-replaced-after-restore:WitnessReplacedAfterRestore
	witness-relisted-after-regrant:WitnessRelistedAfterRegrant
	wide-engines:pass
	wide-stints:pass
	wide-timeouts:pass
	wide-handover-writes:pass
	wide-restore-handover:pass
)

readonly COVERED=(
	internal/directconn/coordination.go
	internal/directconn/engine.go
	internal/directconn/fence.go
	internal/directconn/host_publication.go
	internal/directconn/host_withdrawal.go
	internal/directconn/lease_redis.go
	internal/directconn/replica.go
	internal/directconn/shutdown.go
	internal/directconn/store.go
	internal/directconn/store_redis.go
	internal/directconn/store_redis_host.go
)

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)

fault() {
	echo "run.sh: FAULT: $*" >&2
	exit 2
}

repository() { # [REPO]
	local repo=${1:-${SILO_REPO:-}}
	[ -n "$repo" ] || repo=$(git -C "$here" rev-parse --show-toplevel) || fault 'not in a repository: set SILO_REPO'
	printf '%s\n' "$repo"
}

fingerprint() { # REPOSITORY
	(
		cd "$1" || exit 1
		list=$(mktemp) && trap 'rm -f "$list"' EXIT
		git ls-files -z -co --exclude-standard -- "${COVERED[@]}" | LC_ALL=C sort -z >"$list" || exit 1
		[ -s "$list" ] || exit 1
		{
			cat "$list"
			xargs -0 git hash-object -- <"$list"
		} | git hash-object --stdin
	)
}

check_fingerprint() { # REPOSITORY
	local want got
	want=$(sed -n 's/^Fingerprint: \([0-9a-f]\{40\}\)$/\1/p' "$here/README.md")
	[ -n "$want" ] || fault 'README.md records no fingerprint'
	got=$(fingerprint "$1") || fault "no fingerprint of $1"
	[ "$got" != "$want" ] || return 0
	echo "run.sh: a covered file changed: README.md records $want, $1 is $got" >&2
	echo "run.sh: git log -1 -S'Fingerprint: $want' -- $here/README.md" >&2
	exit 3
}

good_jar() { # FILE
	[ -f "$1" ] && [ "$(wc -c <"$1")" -eq "$TLC_BYTES" ] && echo "$TLC_SHA256  $1" | sha256sum --check --quiet - >&2
}

# fetch_jar leaves the verified jar alone in its own folder: its manifest loads jars that lie beside it.
fetch_jar() { # DEST
	local cache=${XDG_CACHE_HOME:-$HOME/.cache}/silo-host-model tmp
	mkdir -p "$cache" "$(dirname -- "$1")"
	# Other runs may share this cache and trim it, so the copy is what gets verified.
	if cp "$cache/tla2tools-1.7.4.jar" "$1" 2>/dev/null && good_jar "$1"; then
		touch "$cache/tla2tools-1.7.4.jar" || true
		return
	fi
	curl --fail --silent --show-error --location --retry 3 --output "$1" "$TLC_URL" || fault "cannot download $TLC_URL"
	good_jar "$1" || fault "the downloaded jar is not the pinned one"
	tmp=$(mktemp "$cache/dl.XXXXXX")
	cp "$1" "$tmp"
	mv "$tmp" "$cache/tla2tools-1.7.4.jar"
}

# tlc runs one configuration of the module in DIR, which holds both, and returns TLC's exit status.
tlc() { # JAR DIR NAME LOG [TLC-FLAG...]
	local jar=$1 dir=$2 name=$3 log=$4
	shift 4
	(
		cd "$dir" || exit 2
		states=$(mktemp -d "$dir/states.XXXXXX") || exit 2
		java -Xmx4g -XX:+UseParallelGC -cp "$jar" tlc2.TLC -workers 4 -lncheck final -checkpoint 0 "$@" \
			-metadir "$states" -config "$name.cfg" SiloHandover.tla
	) >"$log" 2>&1
}

states_line() { # LOG
	grep -E '^[0-9]+ states generated, [0-9]+ distinct states found' "$1" | tail -1 || true
}

# completed: TLC finished the whole search with no error, no warning and a nonzero number of states.
completed() { # LOG RC
	[ "$2" = 0 ] &&
		grep -qx 'Model checking completed\. No error has been found\.' "$1" &&
		! grep -q 'Warning' "$1" &&
		[[ $(states_line "$1") =~ ^[1-9][0-9]*\ states\ generated,\ [1-9][0-9]*\ distinct\ states\ found,\ 0\ states\ left\ on\ queue\.$ ]]
}

violated() { # LOG RC INVARIANT
	[ "$2" = 12 ] && grep -qxF "Error: Invariant $3 is violated." "$1"
}

# action_counts prints "step count" from the last coverage block of a TLC log. TLC can report a part of Next under the
# name Next with that part's position, and the step written there gets the count.
action_counts() { # MODULE-FILE LOG
	awk '
		NR == FNR { text[FNR] = $0; next }
		/^The coverage statistics/ { split("", total); next }
		/^<[A-Za-z0-9_]+ line [0-9]+, .* of module SiloHandover( \([0-9 ]+\))?>: [0-9]+:[0-9]+$/ {
			name = substr($1, 2)
			if (name == "Next" && match($0, /\([0-9]+ [0-9]+ [0-9]+ [0-9]+\)>/)) {
				split(substr($0, RSTART + 1, RLENGTH - 3), at, " ")
				place = substr(text[at[1]], at[2])
				if (match(place, /[A-Za-z][A-Za-z0-9_]*/)) name = substr(place, RSTART, RLENGTH)
			}
			n = split($0, part, ":")
			total[name] += part[n]
		}
		END { for (name in total) print name, total[name] }
	' "$1" "$2"
}

# next_steps prints the steps of Next, reading up to the definition that follows it. A line there that is no step fails.
next_steps() { # MODULE-FILE
	awk '
		/^Next ==$/ { inside = 1; next }
		!inside || /^[[:space:]]*$/ { next }
		/^[[:space:]]+\\\/ [A-Za-z][A-Za-z0-9_]*$/ { print $2; n++; next }
		/^[A-Za-z][A-Za-z0-9_]*(\(.*\))? ==/ { done = 1; exit }
		{ print "unread line in Next: " $0 > "/dev/stderr"; exit }
		END { if (!done || !n) exit 1 }
	' "$1"
}

empty_dir() { # DIR
	mkdir -p "$1" || fault "cannot make $1"
	[ -z "$(ls -A "$1")" ] || fault "$1 is not empty"
}

check_models() { # OUT
	local out=$1 work jar entry name want rc verdict start steps step sum failed=0
	local -a extra
	local -A listed=()
	empty_dir "$out"
	out=$(cd -- "$out" && pwd -P)
	work=$(mktemp -d)
	# shellcheck disable=SC2064 # The folder just made is the one to remove.
	trap "rm -rf -- '$work'" EXIT
	jar=$work/tlc/tla2tools.jar
	fetch_jar "$jar"
	mkdir "$work/model"
	cp "$here/SiloHandover.tla" "$here"/*.cfg "$work/model/"
	for entry in "${CHECKS[@]}"; do
		name=${entry%%:*}
		listed[$name.cfg]=1
		[ -f "$work/model/$name.cfg" ] || fault "no $name.cfg"
		[ "${entry#*:}" = pass ] || continue
		for want in "${PROMISES[@]}"; do
			grep -qx "[[:space:]]*$want" "$work/model/$name.cfg" || fault "$name.cfg does not check $want"
		done
	done
	for name in "$work"/model/*.cfg; do
		[ -n "${listed[${name##*/}]:-}" ] || fault "${name##*/} is not in CHECKS"
	done
	steps=$(next_steps "$work/model/SiloHandover.tla") || fault 'the steps of Next could not be read from the module'

	: >"$out/summary.txt"
	: >"$work/counts"
	for entry in "${CHECKS[@]}"; do
		name=${entry%%:*}
		want=${entry#*:}
		extra=()
		[[ $want != pass || $name == wide-* ]] || extra=(-coverage 1)
		start=$SECONDS
		rc=0
		tlc "$jar" "$work/model" "$name" "$out/$name.log" "${extra[@]}" || rc=$?
		verdict=FAIL
		if [ "$want" = pass ]; then
			if completed "$out/$name.log" "$rc"; then
				verdict=ok
				[ "${#extra[@]}" -eq 0 ] || action_counts "$work/model/SiloHandover.tla" "$out/$name.log" >>"$work/counts"
			fi
		elif violated "$out/$name.log" "$rc" "$want"; then
			verdict=ok
		fi
		printf '%-4s %-32s want=%-34s rc=%-3s secs=%-4s %s\n' "$verdict" "$name" "$want" "$rc" \
			"$((SECONDS - start))" "$(states_line "$out/$name.log")" | tee -a "$out/summary.txt"
		if [ "$verdict" != ok ]; then
			failed=1
			echo "----- last lines of $name.log"
			tail -n 80 "$out/$name.log"
			echo "-----"
		fi
	done

	for step in $steps; do
		sum=$(awk -v s="$step" '$1 == s { n += $2 } END { print n + 0 }' "$work/counts")
		if [ "$sum" -eq 0 ]; then
			echo "FAIL coverage: step $step never happens in a passing configuration" | tee -a "$out/summary.txt"
			failed=1
		fi
	done
	cp "$work/counts" "$out/coverage.txt"
	echo "checked ${#CHECKS[@]} configurations and $(wc -w <<<"$steps") steps in ${SECONDS}s, failed=$failed" |
		tee -a "$out/summary.txt"
	return "$failed"
}

main() {
	local repo
	case ${1:-} in
		--fingerprint)
			repo=$(repository "${2:-}")
			fingerprint "$repo"
			;;
		--check-fingerprint)
			repo=$(repository "${2:-}")
			check_fingerprint "$repo"
			;;
		--models)
			[ $# -eq 2 ] || fault 'usage: run.sh --models OUT'
			check_models "$2"
			;;
		*)
			[ $# -eq 1 ] && [[ $1 != -* ]] || fault 'usage: run.sh OUT'
			repo=$(repository)
			check_fingerprint "$repo"
			check_models "$1"
			;;
	esac
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
	main "$@"
fi
