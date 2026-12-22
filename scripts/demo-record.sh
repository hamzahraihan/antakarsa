#!/usr/bin/env bash
# Replay the docs/demo.md scenario against the scripted `fake` agent.
#
# Every command is printed before it runs, so the output doubles as a readable
# transcript. Run it directly to watch the demo, or under a terminal recorder
# to capture it:
#
#   script -q -e -c "bash scripts/demo-record.sh" docs/media/demo.typescript \
#     -T docs/media/demo.timing
#   python3 scripts/demo-record-cast.py --typescript docs/media/demo.typescript \
#     --timing docs/media/demo.timing --out docs/media/demo.cast
#
# On a machine with asciinema, record straight to a cast instead:
#
#   asciinema rec --command "bash scripts/demo-record.sh" docs/media/demo.cast
#
# It builds ./antakarsa, works in a throwaway repository under $TMPDIR, and
# uses no real agent, no tokens and no network. It never touches the real
# repository or the user's home directory. Needs bash, git, go and python3.
# Set AK_DEMO_KEEP=1 to keep the scratch directory for inspection.
set -u

# The demo must behave the same whatever Antakarsa environment it runs in
# (for example a session launched by Antakarsa itself, which exports
# ANTAKARSA_WORKTREE_ROOT). Clear the switches that would move worktrees,
# pick another agent or enable the sandbox, and use the defaults.
unset ANTAKARSA_WORKTREE_ROOT ANTAKARSA_AGENT ANTAKARSA_SANDBOX \
	ANTAKARSA_DEPTH ANTAKARSA_AGENTS_DIR ANTAKARSA_ALLOW_REPO_AGENTS

repo_root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/ak-demo.XXXXXX") || exit 1
bin="$work/antakarsa"

cleanup() {
	if [ "${AK_DEMO_KEEP:-0}" = 1 ]; then
		printf '\nscratch directory kept: %s\n' "$work" >&2
	else
		rm -rf "$work"
	fi
}
trap cleanup EXIT

# say and the prompt lines go to stderr so a function can print to the
# terminal while its stdout is captured for a task ID.
say() { printf '$ %s\n' "$*" >&2; }

run() {
	say "$@"
	"$@"
	local rc=$?
	if [ "$rc" -ne 0 ]; then
		printf '(exit %d)\n' "$rc" >&2
	fi
	return 0
}

short() { printf '%s...' "${1:0:10}"; }

create() {
	local name=$1 out
	say "antakarsa create-task --name $name --prompt \"change $name\" --json"
	out=$(antakarsa create-task --name "$name" --prompt "change $name" --json)
	printf '%s\n' "$out" >&2
	printf '%s' "$out" | sed -n 's/.*"task_id": *"\([^"]*\)".*/\1/p'
}

# --- build ---------------------------------------------------------------

say "go build -o antakarsa ./cmd/antakarsa"
if ! (cd "$repo_root" && CGO_ENABLED=0 go build -o "$bin" ./cmd/antakarsa); then
	printf 'build failed\n' >&2
	exit 1
fi
export PATH="$work:$PATH"

# --- scratch repository --------------------------------------------------

say "git init -b main demo && cd demo"
mkdir "$work/demo" && cd "$work/demo" || exit 1
git init -q -b main
git config user.email demo@example.com
git config user.name Demo

say "echo base > a.txt && git add . && git commit -m base"
echo base > a.txt
git add .
git commit -q -m base

say "export ANTAKARSA_MAX_CONCURRENT=3"
export ANTAKARSA_MAX_CONCURRENT=3
printf '\n' >&2

# --- three tasks ---------------------------------------------------------

id_alpha=$(create alpha)
id_beta=$(create beta)
id_gamma=$(create gamma)
printf '\n' >&2

# wait returns as soon as any listed task finishes, so retry while tasks run,
# exactly as the e2e test does.
pending="$id_alpha,$id_beta,$id_gamma"
attempt=0
while [ -n "$pending" ] && [ "$attempt" -lt 10 ]; do
	attempt=$((attempt + 1))
	say "antakarsa wait --task-ids $(short "$id_alpha"),$(short "$id_beta"),$(short "$id_gamma") --timeout 60 --json"
	out=$(antakarsa wait --task-ids "$pending" --timeout 60 --json)
	printf '%s\n' "$out"
	pending=$(printf '%s' "$out" | python3 -c '
import json, sys
tasks = json.load(sys.stdin)["tasks"]
print(",".join(t["task_id"] for t in tasks if t["status"] == "running"))
')
done
printf '\n' >&2

# --- inspect alpha -------------------------------------------------------

run antakarsa get-diff --task-id "$id_alpha" --stat --json
run antakarsa check-conflicts --task-id "$id_alpha" --json
printf '\n' >&2

# --- merge alpha and beta ------------------------------------------------

run antakarsa merge-task --task-id "$id_alpha" --confirm --json
run antakarsa merge-task --task-id "$id_beta" --confirm --json
printf '\n' >&2

# --- the third task conflicts -------------------------------------------

say "echo conflict > .ak/worktree-gamma/result.txt"
echo conflict > .ak/worktree-gamma/result.txt

say 'git -C .ak/worktree-gamma commit -am "conflicting change"'
git -C .ak/worktree-gamma commit -qam "conflicting change"

run antakarsa check-conflicts --task-id "$id_gamma" --json
run antakarsa merge-task --task-id "$id_gamma" --confirm --json
run antakarsa get-status --task-id "$id_gamma" --json
printf '\n' >&2

# --- removing a conflicted worktree needs force --------------------------

run antakarsa kill-task --task-id "$id_gamma" --confirm --json
run antakarsa kill-task --task-id "$id_gamma" --confirm --force --json
