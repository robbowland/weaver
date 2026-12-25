#!/bin/bash
# weaver on Rex, end to end, smoke: `wvr` starts its session on a
# throwaway Rex server of its own, a thread opens in a Rex session of its
# own with its review panel (a fake tuicr) and its agent, the agent's hooks
# reach its state under the session's Rex key, and quitting ends the
# sessions. Its own server, state, config, Claude Code dir
# and PATH, with a fake agent: never your Rex, agents or keys. Skipped
# without rex.
#   test/rex.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd -P)
ROOT=${HERE%/test}
command -v rex >/dev/null || { echo "SKIP rex is not installed"; exit 0; }
# A Unix socket's path has room for about 100 bytes: not $TMPDIR's.
AT=$(mktemp -d /tmp/weaver-rex.XXXXXX)
S=wr$$
unset WEAVER_RESTORE LINEAR_API_KEY WEAVER_AGENT
# Every Rex variable but where rex is (REX_BIN_DIR) is the caller's: gone.
# Rex keeps a server's runtime files under REX_RUNTIME_DIR: here, never in
# your Rex's directory, and rex never falls back to your server.
for v in $(compgen -e | grep '^REX_' | grep -v '^REX_BIN_DIR$'); do unset "$v"; done
export REX_RUNTIME_DIR=$AT/run REX_SERVER=unix://$AT/r.sock REX_CONFIG=$AT/init.lua WEAVER_SESSION=$S
export XDG_STATE_HOME=$AT/state XDG_CONFIG_HOME=$AT/config XDG_DATA_HOME=$AT/data CLAUDE_CONFIG_DIR=$AT/claude
export CODEX_HOME=$AT/codex
export WEAVER_SELF_SETUP=0 TERM=xterm-256color
SD=$XDG_STATE_HOME/weaver
mkdir -p "$AT/bin" "$SD" "$AT/claude/sessions" "$XDG_CONFIG_HOME"
# Rex's configuration loads weaver's keys, as the guide says, from before
# wvr has first written them (the server reads it as it starts).
printf 'pcall(require, "weaver")\n' >"$AT/init.lua"
# A fake agent: notes its arguments and pid by its block, then waits as a
# shell. One that resumes a conversation runs Rex's hook, as Claude Code
# does, which has Rex start the program named claude above it again after a
# restart: so a program runs the script.
cat >"$AT/claude.sh" <<EOF
b=\${REX_BLOCK#block:}
printf '%s\n' "\$@" >"$AT/args.\$b"
echo \$PPID >"$AT/pid.\$b"
if [ "\$1" = --resume ]; then
	printf '{"hook_event_name":"SessionStart","source":"resume","session_id":"%s"}' "\$2" |
		"$(command -v rex)" __internal session-start --agent claude >"$AT/told.\$b" 2>&1
fi
exec bash --noprofile --norc -i
EOF
cat >"$AT/claude.go" <<EOF
package main

import (
	"os"
	"os/exec"
)

func main() {
	c := exec.Command("/bin/bash", append([]string{"$AT/claude.sh"}, os.Args[1:]...)...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	_ = c.Run()
}
EOF
go build -o "$AT/bin/claude" "$AT/claude.go" || exit 1
# Codex assigns the ID. Run its hook as Codex does, through a shell.
cat >"$AT/bin/codex" <<'EOF'
#!/bin/bash
printf '%s\n' "$@" >"$CODEX_HOME/args.${REX_BLOCK#block:}"
hook=$(jq -r '.hooks.SessionStart[0].hooks[0].command' "$CODEX_HOME/hooks.json")
printf '{"hook_event_name":"SessionStart","source":"startup","session_id":"codex-1","cwd":"%s"}' "$PWD" | sh -c "$hook"
exec bash --noprofile --norc -i
EOF
chmod +x "$AT/bin/codex"
# A fake tuicr: notes how the review panel ran it, and what its e would
# edit with, then ends, as q does; while tuicr.hold is there, stays open
# as tuicr does until you quit it.
cat >"$AT/bin/tuicr" <<EOF
#!/bin/bash
printf '%s\n' "\$*" >>"$AT/tuicr.runs"
printf '%s\n' "\$EDITOR" >"$AT/tuicr.editor"
[ -e "$AT/tuicr.hold" ] && exec sleep 60
sleep 1
EOF
chmod +x "$AT/bin/tuicr"
(cd "$ROOT" && go build -o "$AT/bin/wvr" ./cmd/wvr) || exit 1
export PATH="$AT/bin:$PATH" WEAVER_CLAUDE="$AT/bin/claude" WEAVER_CODEX="$AT/bin/codex" WEAVER_TUICR="$AT/bin/tuicr"
mkdir -p "$CODEX_HOME"
wvr setup >"$AT/setup.out" || exit 1
git init -q -b main "$AT/repo" && git -C "$AT/repo" -c user.email=t@e -c user.name=t commit -q --allow-empty -m init
# Its review base: origin's main, where main left it.
git -C "$AT/repo" update-ref refs/remotes/origin/main HEAD
FORK=$(git -C "$AT/repo" rev-parse HEAD)
# The server's terminals take its environment: PATH has this build's wvr
# first, else home starts again as the wvr installed (installs.go).
# Rex's server runs weaver's keys' commands with its own environment: the
# app's, with no rex on PATH and no REX_BIN_DIR. As here: PATH without any
# directory that has a rex (its terminals have theirs: Rex sets REX_BIN_DIR
# in them).
REXCMD=$(command -v rex)
NOREX=$(printf '%s' "$PATH" | tr ':' '\n' | while read -r d; do [ -x "$d/rex" ] || printf '%s:' "$d"; done)
serve() {
	env -u REX_BIN_DIR PATH="${NOREX%:}" \
		"$REXCMD" server run --listen "$REX_SERVER" --state-dir "$AT/rexstate" --config "$AT/init.lua" >>"$AT/server.log" 2>&1 &
	server=$!
}
serve
cleanup() {
	kill "$server" 2>/dev/null
	wait "$server" 2>/dev/null
	rm -f /tmp/weaver-$(id -u)/rex-${S}[._]*
	rm -rf "$AT"
}
trap cleanup EXIT

pass=0 fail=0
ok() {
	if [ "$2" = "$3" ]; then
		echo "PASS $1"
		pass=$((pass + 1))
	else
		echo "FAIL $1: got [$2] want [$3]"
		fail=$((fail + 1))
		return 1
	fi
}
waitfor() {
	local i
	for ((i = 0; i < ${2:-50}; i++)); do
		eval "$1" && return 0
		sleep 0.1
	done
	return 1
}
R() { rex --autostart=false "$@"; }
waitfor 'R api call server.status "{}" >/dev/null 2>&1' 100
sid() { R api call session.list '{}' | jq -r --arg s "$S" '.sessions[] | select(.label == $s) | .session_id'; }
# view [SESSION]: the session's view (home's).
view() { R api call session.view "{\"session_id\":\"${1:-$SID}\"}"; }
# windows [SESSION]: each window's label and how many terminals it has.
windows() { view "$@" | jq -r '[.windows[] | "\(.label)/\([.layers[] | select(.kind == "tiled") | .blocks[]] | length)"] | join(" ")'; }
# block_at SESSION N I: the I-th block (from the left) of window N (from 1).
block_at() { view "$1" | jq -r --argjson n "$2" --argjson i "$3" '.windows[$n - 1].layers[] | select(.kind == "tiled") | .layout.split | [.before.block_id, .after.block_id][$i]'; }
num() { head -n 1 "$SD/rex/u/$(printf '%s' "$1" | tr ':' '_')"; }
# threads: the sessions Rex runs that weaver's record makes threads of
# home's (by id: Rex's labels are anyone's to change).
threads() {
	local live f
	live=$(R api call session.list '{}' | jq -r '.sessions[].session_id')
	for f in "$SD"/rex/sessions/*; do
		[ "$(sed -n 4p "$f")" = "$SID" ] || continue
		f=$(basename "$f" | sed 's/_/:/')
		printf '%s\n' "$live" | grep -qx "$f" && echo "$f"
	done
}
label() { R api call session.list '{}' | jq -r --arg s "$1" '.sessions[] | select(.session_id == $s) | .label'; }

# --- weaver: home first with the board
wvr >"$AT/start.out" 2>&1
SID=$(sid)
waitfor 'ls /tmp/weaver-$(id -u)/rex-$S.fzf.*.sock >/dev/null 2>&1' 100
ok "start: a Rex session of its name, home in its first window, the board in it" \
	"$([ -n "$SID" ] && echo session)|$(windows)|$(ls /tmp/weaver-$(id -u)/rex-$S.fzf.*.sock 2>/dev/null | wc -l | tr -d ' ')" \
	"session|home/1|1" ||
	{
		echo "  home shows:"
		R capture -s "$SID" -b "$(view | jq -r '.windows[0].layers[0].blocks[0].block_id')" --trim | sed 's/^/  | /'
	}
ok "start: weaver's keys written beside Rex's init.lua, and Rex told to read them" \
	"$(grep -c "local wvr = \"$AT/bin/wvr\"" "$AT/weaver.lua")|$(grep -c 'require("weaver")' "$AT/start.out")|$(R api call client.keymap '{}' | jq '[.bindings[] | select(.source | startswith("weaver.lua"))] | length')" "1|0|11"

# --- wvr in a Rex session weaver did not make (any Rex terminal's):
# weaver's session, shown, never a board of that one
OTHER=$(R api call session.create '{"label":"other"}' | jq -r .session_id)
REX_SESSION=$OTHER perl -e 'alarm 10; exec @ARGV' wvr >"$AT/other.out" 2>&1
ok "start in another Rex session: weaver's shown, no second one, no board there" \
	"$(sid | wc -l | tr -d ' ')|$(ls /tmp/weaver-$(id -u)/rex-$S.fzf.*.sock /tmp/weaver-$(id -u)/rex-${OTHER#session:}.fzf.*.sock 2>/dev/null | wc -l | tr -d ' ')|$(grep -c "the $S session runs in Rex" "$AT/other.out")" \
	"1|1|1" || sed 's/^/  other: /' "$AT/other.out"
R api call session.destroy "{\"session_id\":\"$OTHER\"}" >/dev/null 2>&1

# --- alt+v on home, as the app presses it: the board is no agent's, so no
# review panel splits into home's window; a message says where reviews are
said() { view | jq -r '[.windows[].layers[] | select(.kind == "floating") | .blocks[].label] | join("|")'; }
k=$(R api call client.key "{\"session_id\":\"$SID\",\"key\":{\"action\":\"press\",\"key\":\"key_v\",\"mods\":\"alt\",\"text\":\"\",\"unshifted_codepoint\":118}}" | jq -r .handled)
waitfor 'said | grep -q "opens a thread"' 50
ok "alt+v on home: no review panel, and a message says v on the board opens one" \
	"$k|$(windows)|$(said)" "true|home/1|weaver: alt+v opens a thread's review: on the board, use v"

# --- a thread (wvr new, here), as Alt N's form makes it
(cd "$AT/repo" && REX_SESSION=$SID wvr new --here 'say hello' >"$AT/new.out" 2>&1)
waitfor '[ -n "$(threads)" ] && [ "$(windows "$(threads)")" = "01 say hello · repo/main/2" ]' 100
T=$(threads)
ok "new: a session of its own, labelled with its name; its window, its review panel on the left and the agent on the right; home as it was" \
	"$(threads | wc -l | tr -d ' ')|$(label "$T")|$(windows "$T")|$(windows)" "1|01 say hello|01 say hello · repo/main/2|home/1"
PB=$(block_at "$T" 1 0) AGB=$(block_at "$T" 1 1)
waitfor '[ -f "$AT/args.${AGB#block:}" ]' 100
AG=$(num "$AGB") PN=$(num "$PB")
ok "new: the agent took the task, asked to name its thread, and its review panel is bound to it" \
	"$(grep -cx 'say hello' "$AT/args.${AGB#block:}")|$(grep -c 'wvr title <name>' "$AT/args.${AGB#block:}")|$(sed 's/.* //' "$SD/rex/cmd/$PN")" "1|1|$AG"
# --- the panel: tuicr on the branch, again each time it ends, as the
# branch is then (what it is run on round by round: TestReviewArgs):
# nothing while the branch has nothing of its own, then, once there is a
# commit, its commits since the fork point, with nvim for its e.
waitfor 'R capture -s "$T" -b "$PB" | grep -q "no changes on this branch yet"' 50
ok "panel: a branch with nothing of its own says so, and runs no tuicr" \
	"$(R capture -s "$T" -b "$PB" | grep -c 'no changes on this branch yet')|$([ -f "$AT/tuicr.runs" ] && echo ran || echo none)" "1|none"
printf 'hello\n' >"$AT/repo/hello.txt"
git -C "$AT/repo" add hello.txt && git -C "$AT/repo" -c user.email=t@e -c user.name=t commit -q -m hello
waitfor 'grep -q -- "^-r " "$AT/tuicr.runs" 2>/dev/null' 60
ok "...a commit: tuicr again, on its commits since the fork point, with nvim for its e" \
	"$(tail -n 1 "$AT/tuicr.runs" 2>/dev/null)|$(cat "$AT/tuicr.editor" 2>/dev/null)" "-r $FORK..HEAD -w --theme micrographics --no-update-check|nvim"
# tuicr open: a commit on top waits for its q; a rewrite of what it was
# launched on (an amend) has it run again on the range as it is now.
runs() { wc -l <"$AT/tuicr.runs" | tr -d ' '; }
touch "$AT/tuicr.hold"
n=$(runs)
waitfor '[ "$(runs)" -gt "$n" ]' 60
n=$(runs)
git -C "$AT/repo" -c user.email=t@e -c user.name=t commit -q --allow-empty -m more
sleep 3
k=$(( $(runs) - n ))
# (the commit tuicr was launched on rewritten: back to it, then amended)
git -C "$AT/repo" reset -q --hard HEAD~1
git -C "$AT/repo" -c user.email=t@e -c user.name=t commit -q --amend --allow-empty -m rewritten
waitfor '[ "$(runs)" -gt "$((n + k))" ]' 60
ok "...open: a commit on top waits for q; a rewrite runs it again" "$k|$(( $(runs) - n ))" "0|1"
rm -f "$AT/tuicr.hold"
# alt+v on the agent with its panel closed: a panel again, on its left.
R api call block.close "{\"session_id\":\"$T\",\"block_id\":\"$PB\"}" >/dev/null
waitfor '[ "$(windows "$T")" = "01 say hello · repo/main/1" ]' 50
R api call session.focus_block "{\"session_id\":\"$T\",\"block_id\":\"$AGB\"}" >/dev/null
k=$(R api call client.key "{\"session_id\":\"$T\",\"key\":{\"action\":\"press\",\"key\":\"key_v\",\"mods\":\"alt\",\"text\":\"\",\"unshifted_codepoint\":118}}" | jq -r .handled)
waitfor '[ "$(windows "$T")" = "01 say hello · repo/main/2" ]' 50
PB=$(block_at "$T" 1 0) PN=$(num "$PB")
ok "alt+v: a closed review panel opens again on the agent's left, bound to it" \
	"$k|$(windows "$T")|$(block_at "$T" 1 1)|$(sed 's/.* //' "$SD/rex/cmd/$PN")" "true|01 say hello · repo/main/2|$AGB|$AG"
# The width passes after a change (settleWidths' `wvr _width`) put back a
# split the Rex app evened out, and leave one you moved since.
ratio() { view "$T" | jq -r '.windows[0].layers[] | select(.kind == "tiled") | .layout.split.ratio'; }
split_at() { R api call session.resize_pane "{\"session_id\":\"$T\",\"before_block_id\":\"$PB\",\"after_block_id\":\"$AGB\",\"direction\":\"horizontal\",\"ratio\":$1}" >/dev/null; }
split_at 0.5
REX_SESSION=$SID wvr _width "$AG"
k=$(ratio)
split_at 0.6
REX_SESSION=$SID wvr _width "$AG"
ok "widths: a split evened out put back, one you moved left be" "$([ "$k" != 0.5 ] && echo back)|$(ratio)" "back|0.6"
# --- weaver's keys, pressed as the Rex app sends a bound key (its bindings
# first), though wvr runs with the server's environment
active() { view | jq -r '.active_window_id as $a | .windows[] | select(.window_id == $a) | .label'; }
alt() { R api call client.key "{\"session_id\":\"$SID\",\"key\":{\"action\":\"press\",\"key\":\"key_$1\",\"mods\":\"alt\",\"text\":\"\",\"unshifted_codepoint\":$(printf '%d' "'$1")}}" | jq -r .handled; }
# Alt j and Alt k are the app's next and previous session, in weaver's
# sessions (home's, a thread's); in another the terminal's.
ok "keys: Alt j and Alt k weaver's in its sessions, not in another" \
	"$(alt j)|$(SID=$T alt k)|$(OTHER=$(R api call session.create '{"label":"other"}' | jq -r .session_id) && SID=$OTHER alt j && R api call session.destroy "{\"session_id\":\"$OTHER\"}" >/dev/null)" "true|true|false"
# In one of weaver's popups its keys are the popup's program's, as a popup
# takes every key: Alt j stays in Ctrl q's card. wvr opens a popup only
# when an app is attached, and none is here, so the card opens in a
# floating layer made as wvr's makes one; wvr opening it (Ctrl q) is
# checked by hand (.claude/skills/testing).
popup() { view | jq -r '[.windows[].layers[] | select(.kind != "tiled") | .layer_id][0] // ""'; }
pblock() { view | jq -r '[.windows[].layers[] | select(.kind != "tiled") | .blocks[0].block_id][0] // ""'; }
R api call session.new_layer "$(jq -nc --arg s "$SID" --arg w "$AT/bin/wvr" '{session_id: $s, bounds: [0.2, 0.2, 0.6, 0.6], focus: true,
	layout: {block: {flavor: "com.superlogical.terminal.shell", label: "weaver", options: {command: [$w, "quit"]}}}}')" >/dev/null
waitfor 'R capture -s "$SID" -b "$(pblock)" 2>/dev/null | grep -q "n keep"' 50
# (The app focuses the popup's block; a server without one leaves it.)
R api call session.focus_block "{\"session_id\":\"$SID\",\"block_id\":\"$(pblock)\"}" >/dev/null
k=$(alt j)
sleep 0.5
ok "keys: in a popup, Alt j is the popup's: Ctrl q's card keeps it" \
	"$k|$(active)|$(R capture -s "$SID" -b "$(pblock)" 2>/dev/null | grep -c "n keep")" "false|home|1" ||
	view | jq -c '.active_window_id as $a | .windows[] | {label, active: (.window_id == $a), f: .focused_block_id[-6:], layers: [.layers[] | {kind, b: [.blocks[].block_id[-6:]]}]}' | sed 's/^/  view: /'
R api call session.close_layer "{\"session_id\":\"$SID\",\"layer_id\":\"$(popup)\"}" >/dev/null 2>&1
waitfor '[ -z "$(popup)" ]' 50
# A card reads its keys raw: ctrl+c is one of them, and leaves it as esc
# would, taking nothing, with weaver's terminal put back (killed, it
# would not be). Here Ctrl q's card, in a block of home's.
QB=$(R run -s "$SID" --focus=false --shell=none --json -c "$AT" -- sh -c 'wvr quit; echo $? >"$1"; exec sleep 60' sh "$AT/quit.st" | jq -r '.block_ids[0]')
waitfor 'R capture -s "$SID" -b "$QB" | grep -q "n keep"' 50
R send-key -s "$SID" -b "$QB" ctrl+c
waitfor '[ -s "$AT/quit.st" ]' 30
ok "keys: ctrl+c leaves a card, taking nothing" "$(cat "$AT/quit.st" 2>/dev/null)|$([ "$(sid)" = "$SID" ] && echo home)" "130|home"
R api call block.close "{\"session_id\":\"$SID\",\"block_id\":\"$QB\"}" >/dev/null 2>&1
ok "new: its thread record, under the session's Rex key and the agent's number" \
	"$(jq -r .num "$SD/rex-${S}_$AG.thread" 2>/dev/null)" "1"

# --- hooks: the agent's state under the session's Rex key and its number
hookj() {
	printf '%s' "$1" | CLAUDE_PID=$(cat "$AT/pid.${AGB#block:}") REX_SESSION=$T REX_BLOCK=$AGB wvr hook >/dev/null
}
CONV=aaaaaaaa-0000-4000-8000-000000000003
ev() { printf '{"session_id":"%s","transcript_path":"/dev/null","cwd":"%s","hook_event_name":"%s"%s}' "$CONV" "$AT/repo" "$1" "${2:-}"; }
hookj "$(ev SessionStart ',"source":"startup"')"
hookj "$(ev UserPromptSubmit ',"prompt":"say hello"')"
ok "hook: working, turn 1, under home's key, its pane in the thread's session" \
	"$(jq -r '"\(.state) \(.turn)"' "$SD/rex-${S}_$AG.json" 2>/dev/null) $(cat "$SD/rex/in/$AG")" "working 1 $T"
ok "status: one working, from home or the thread" "$(REX_SESSION=$SID wvr status)|$(REX_SESSION=$T wvr status)" "[/] 1|[/] 1"

hookj "$(ev Stop ',"prompt_id":"p1","last_assistant_message":"hello"')"
seen() { jq -r '"\(.state) \(.seen)"' "$SD/rex-${S}_$AG.json"; }
k=$(seen)
REX_SESSION=$SID wvr next >/dev/null 2>&1
ok "seen: a thread done is new until alt+1 takes you to it" "$k|$(seen)" "done false|done true"

# --- the agent names its thread (wvr title, as its first prompt asks):
# the board, its window and its session in Rex's sidebar take the name
REX_SESSION=$T REX_BLOCK=$AGB wvr title "Say hello politely" >/dev/null 2>&1
waitfor '[ "$(windows "$T")" = "01 Say hello politely · repo/main/2" ]' 50
ok "title: the agent's name for its thread, on the board, its window and its session" \
	"$(windows "$T")|$(label "$T")|$(REX_SESSION=$SID wvr ls 2>/dev/null | grep -c 'Say hello politely')" "01 Say hello politely · repo/main/2|01 Say hello politely|1"
# --- the board's edits: rename, with its keys in Alt y's popover, and hold
PK=$(R api call session.new_layer "$(jq -nc --arg s "$SID" --arg w "$AT/bin/wvr" --arg f "$AT/peek" --arg p "$AG" '{session_id: $s, bounds: [0.1, 0.1, 0.8, 0.8], focus: true,
	layout: {block: {flavor: "com.superlogical.terminal.shell", label: "weaver", options: {command: [$w, "_peek", $f, $p]}}}}')" | jq -r '.block_ids[0]')
peeks() { R capture -s "$SID" -b "$PK" 2>/dev/null | grep -q "$1"; }
waitfor 'peeks "Say hello politely"' 50
R send -s "$SID" -b "$PK" r
waitfor 'peeks "rename 01 › Say hello politely"' 50
R send-key -s "$SID" -b "$PK" ctrl+u
R send -s "$SID" -b "$PK" Greet
R send-key -s "$SID" -b "$PK" ctrl+e
R send -s "$SID" -b "$PK" ing
waitfor 'peeks "rename 01 › Greeting"' 50
R send-key -s "$SID" -b "$PK" enter
waitfor '[ "$(windows "$T")" = "01 Greeting · repo/main/2" ]' 50
ok "rename on the board: the thread takes the name, its window and its session too, ctrl+e no way out of it" \
	"$(windows "$T")|$(label "$T")|$(jq -r .title "$SD/rex-${S}_$AG.thread" 2>/dev/null)|$(cat "$AT/peek" 2>/dev/null)" "01 Greeting · repo/main/2|01 Greeting|Greeting|"
R send -s "$SID" -b "$PK" q
waitfor '! peeks .' 50
k=$(REX_SESSION=$T REX_BLOCK=$AGB wvr title "Something else" 2>&1)
ok "title: a name you gave stays yours, whatever its agent calls it" \
	"$(jq -r .title "$SD/rex-${S}_$AG.thread" 2>/dev/null)|$(windows "$T")|$(printf '%s' "$k" | grep -c 'keeps your name')" "Greeting|01 Greeting · repo/main/2|1"
REX_SESSION=$T REX_BLOCK=$AGB wvr title --new-topic "Say goodbye" >/dev/null 2>&1
waitfor '[ "$(windows "$T")" = "01 Say goodbye · repo/main/2" ]' 50
ok "title --new-topic: its agent's name for a new topic replaces yours" \
	"$(jq -r '.title // ""' "$SD/rex-${S}_$AG.thread" 2>/dev/null)|$(windows "$T")|$(label "$T")" "|01 Say goodbye · repo/main/2|01 Say goodbye"
# Named again, as the checks below know it, in wvr rename's window, with a
# click on its RENAME.
PK=$(R api call session.new_layer "$(jq -nc --arg s "$SID" --arg w "$AT/bin/wvr" --arg p "$AG" '{session_id: $s, bounds: [0.1, 0.1, 0.8, 0.8], focus: true,
	layout: {block: {flavor: "com.superlogical.terminal.shell", label: "weaver", options: {command: [$w, "rename", $p]}}}}')" | jq -r '.block_ids[0]')
waitfor 'peeks "⏎ RENAME"' 50
R send-key -s "$SID" -b "$PK" ctrl+u
R send -s "$SID" -b "$PK" Greeting
waitfor 'peeks "name *Greeting"' 50
at=$(R capture -s "$SID" -b "$PK" | awk '/⏎ RENAME/ { print index($0, "RENAME") - 2 ";" NR }')
R send -s "$SID" -b "$PK" $'\033[<0;'"$at"$'M\033[<0;'"$at"m
waitfor '[ "$(windows "$T")" = "01 Greeting · repo/main/2" ]' 50
ok "rename window: a click on its RENAME takes the name" "$(windows "$T")" "01 Greeting · repo/main/2"
k=$(REX_SESSION=$SID wvr move reviews 2>&1)
ok "move where no agent runs: says to run it in one, not its usage" \
	"$k" "weaver: wvr move files the thread of the agent it runs in, or pane-id's: run it there"
# Rex's labels are anyone's (Claude Code's agents rename their sessions:
# Rex's SessionStart hook asks every agent to, a helper in a window of the
# thread's session included): weaver finds the thread by id, and names its
# session and window as the thread again as soon as Rex says they changed.
R session rename "$T" demo-helper >/dev/null
R api call session.set_window_label "{\"session_id\":\"$T\",\"window_id\":\"$(view "$T" | jq -r '.windows[0].window_id')\",\"label\":\"demo-window\"}" >/dev/null
waitfor '[ "$(label "$T")" = "01 Greeting" ] && [ "$(windows "$T")" = "01 Greeting · repo/main/2" ]' 50
ok "a thread's session and window renamed in Rex: weaver's names again, still the thread, its agent still followed" \
	"$(label "$T")|$(windows "$T")|$(threads)|$(REX_SESSION=$SID wvr ls 2>/dev/null | grep -c Greeting)" "01 Greeting|01 Greeting · repo/main/2|$T|1"
# --- a helper: an agent the thread's agent starts in a window of the
# thread's session (the weaver skill's way), reporting as agents do
HS=aaaaaaaa-0000-4000-8000-000000000001
mkdir -p "$AT/claude/projects/repo"
printf '{"type":"user","cwd":"%s","gitBranch":"main","message":{"role":"user","content":"check the tests"}}\n' "$AT/repo" \
	>"$AT/claude/projects/repo/$HS.jsonl"
HB=$(R window new -s "$T" helper --focus=false -c "$AT/repo" --shell=none --json -- "$AT/bin/claude" "check the tests" | jq -r '.block_ids[0]')
waitfor '[ -f "$AT/pid.${HB#block:}" ]' 100
helperj() {
	printf '%s' "$1" | CLAUDE_PID=$(cat "$AT/pid.${HB#block:}") REX_SESSION=$T REX_BLOCK=$HB wvr hook >/dev/null
}
hev() { printf '{"session_id":"%s","transcript_path":"/dev/null","cwd":"%s","hook_event_name":"%s"%s}' "$HS" "$AT/repo" "$1" "${2:-}"; }
helperj "$(hev SessionStart ',"source":"startup"')"
helperj "$(hev UserPromptSubmit ',"prompt":"check the tests"')"
helperj "$(hev Stop ',"prompt_id":"h1","last_assistant_message":"tests pass"')"
HP=$(num "$HB")
ok "helper: a window of the thread's session, weaver following its agent" \
	"$(windows "$T")|$(jq -r .state "$SD/rex-${S}_$HP.json" 2>/dev/null) $(cat "$SD/rex/in/$HP")" "01 Greeting · repo/main/2 helper/1|done $T"
# The board of every thread lists threads: the helper waiting on a
# permission makes its thread need you. The thread's own board (alt+Y's)
# lists its agent and the helper, by its window's label; alt+1 goes to the
# helper's window.
helperj "$(hev UserPromptSubmit ',"prompt":"run them"')"
helperj "$(hev PermissionRequest ',"tool_name":"Bash","tool_input":{"command":"go test ./..."}')"
board() { REX_SESSION=$SID COLUMNS=160 wvr ls 2>/dev/null; }
ok "boards: every thread's has the thread, needing you for its helper; the thread's own has both" \
	"$(board | grep -c 'helper: ')|$(board | grep -c 'check the tests')|$(LS_SESSION=$T board | grep -c 'Greeting')|$(LS_SESSION=$T board | grep -c 'helper')" "1|0|1|1"
focused() { view "$T" | jq -r '.active_window_id as $a | .windows[] | select(.window_id == $a) | .focused_block_id'; }
agent_focus() { R api call session.focus_block "{\"session_id\":\"$T\",\"block_id\":\"$AGB\"}" >/dev/null; }
# enter on the thread's row (the board's jump) goes where its wait is.
agent_focus
REX_SESSION=$SID wvr _goto "$AG" "" >/dev/null 2>&1
waitfor '[ "$(focused)" = "$HB" ]' 50
k=$(focused)
agent_focus
REX_SESSION=$SID wvr next >/dev/null 2>&1
waitfor '[ "$(focused)" = "$HB" ]' 50
ok "enter on the thread, and alt+1: to the helper that needs you, in its window" "$k|$(focused)" "$HB|$HB"
helperj "$(hev Stop ',"prompt_id":"h2","last_assistant_message":"tests pass"')"
# A helper merely done is its thread's to look at, not alt+1's.
agent_focus
REX_SESSION=$SID wvr next >/dev/null 2>&1
sleep 0.5
ok "alt+1: past a helper that is done" "$(focused)" "$AGB"
# A helper's thread is the agent's that started it: a thread's command
# run in the helper says so, not to adopt it, which would take it out.
k=$(REX_SESSION=$T REX_BLOCK=$HB wvr move reviews 2>&1)
ok "move run by a helper: refused, the thread the agent's that started it" \
	"$k|$(jq -r '.group // "none"' "$SD/rex-${S}_$AG.thread" 2>/dev/null)" \
	"weaver: this agent is a helper: thread 01 belongs to the agent that started it|none"
# Adopted: its agent ends with its window, its conversation resumes as a
# thread in a session of its own.
REX_SESSION=$SID wvr adopt "$HP" >"$AT/adopt.out" 2>&1
waitfor '[ "$(threads | wc -l | tr -d " ")" = 2 ]' 100
A=$(threads | grep -vx "$T")
AB=$(block_at "$A" 1 1)
waitfor '[ -f "$AT/args.${AB#block:}" ]' 100
ok "adopt: the helper's window goes, its conversation resumes in a thread's session of its own" \
	"$(windows "$T")|$(label "$A")|$(windows "$A")|$(tr '\n' ' ' <"$AT/args.${AB#block:}" 2>/dev/null)|$([ -f "$SD/rex-${S}_$HP.json" ] && echo kept)" \
	"01 Greeting · repo/main/2|02 check the tests|02 check the tests · repo/main/2|--resume $HS |" ||
	sed 's/^/  adopt: /' "$AT/adopt.out"
REX_SESSION=$SID wvr close --yes "$(num "$AB")" >/dev/null 2>&1
waitfor '[ "$(threads)" = "$T" ]' 100
ok "close: the adopted thread's session goes, the other stays" "$(threads)|$(label "$A")" "$T|"
# A helper done and folded in: the thread's agent closes its window (the
# weaver skill's last step), which ends it. Not a crash: it leaves the
# boards and weaver's state, and nothing is kept to resume.
HB=$(R window new -s "$T" tests --focus=false -c "$AT/repo" --shell=none --json -- "$AT/bin/claude" "add a test" | jq -r '.block_ids[0]')
waitfor '[ -f "$AT/pid.${HB#block:}" ]' 100
HS=aaaaaaaa-0000-4000-8000-000000000002
helperj "$(hev SessionStart ',"source":"startup"')"
helperj "$(hev Stop ',"prompt_id":"h3","last_assistant_message":"added"')"
HP=$(num "$HB")
k=$(LS_SESSION=$T board | grep -c tests)
R window close -s "$T" "$(view "$T" | jq -r --arg b "$HB" '.windows[] | select([.layers[].blocks[].block_id] | index($b)) | .window_id')"
waitfor '[ "$(windows "$T")" = "01 Greeting · repo/main/2" ]' 50
k="$k|$(LS_SESSION=$T board | grep -c tests)"
ok "a helper's window closed: gone from its thread's board and weaver's state, nothing lost" \
	"$k|$([ -f "$SD/rex-${S}_$HP.json" ] && echo kept)|$(ls "$SD"/lost/ 2>/dev/null | wc -l | tr -d ' ')" "1|0||0"
held() { for f in "$SD"/lost/*.json; do [ -f "$f" ] && jq -r 'select(.held > 0) | "\(.note)|\(.state.session_id)"' "$f"; done; }
REX_SESSION=$SID wvr hold "$AG" "write the reply" >"$AT/hold.out" 2>&1
waitfor '[ -z "$(threads)" ]' 100
ok "hold: its session goes, home stays, the thread kept as held with your note" "$(threads)|$(windows)|$(held)" "|home/1|write the reply|$CONV" ||
	sed 's/^/  hold: /' "$AT/hold.out"
REX_SESSION=$SID wvr resume --all >/dev/null 2>&1
sleep 1
ok "...resume --all (what the session lost) leaves it waiting" "$(threads)|$(held | wc -l | tr -d ' ')" "|1"
REX_SESSION=$SID wvr resume $CONV >"$AT/resume.out" 2>&1
waitfor '[ -n "$(threads)" ] && [ "$(windows "$(threads)")" = "01 Greeting · repo/main/2" ]' 100
T=$(threads) AGB=$(block_at "$T" 1 1)
waitfor '[ -f "$AT/args.${AGB#block:}" ]' 100
ok "...resumed, it comes back in a session of its own, named and on its conversation" \
	"$(windows "$T")|$(tr '\n' ' ' <"$AT/args.${AGB#block:}" 2>/dev/null)|$(held | wc -l | tr -d ' ')" "01 Greeting · repo/main/2|--resume $CONV |0" ||
	sed 's/^/  resume: /' "$AT/resume.out"
AG=$(num "$AGB")
# Before its agent's first hook, a resumed thread is its own session's, and
# its own board has it.
ok "...resumed, its state is its own session's before any hook, on its board" \
	"$(cat "$SD/rex/in/$AG")|$(LS_SESSION=$T board | grep -c Greeting)" "$T|1"
hookj "$(ev SessionStart ',"source":"resume"')"
# Weaver alone starts a thread's agent again (below): Rex, told how to,
# would run the conversation first, and weaver leaves one that runs alone.
told() { R api call com.superlogical.terminal.program_resume_records "{\"session_id\":\"$T\",\"block_id\":\"${1:-$AGB}\"}" | jq -c '[.records[].command]'; }
waitfor '[ -s "$AT/told.${AGB#block:}" ]' 50
waitfor '[ "$(told)" != "[]" ]' 15
ok "...resumed, Rex's hook in it has not had Rex start it again too" \
	"$([ -s "$AT/told.${AGB#block:}" ] && echo ran)|$(told)" "ran|[]"

# --- Rex restarts: it brings the sessions back, their ids and all, a shell
# in each terminal, or the agent that told Rex how to start it again: a
# helper's. wvr starts home again and the thread, back on its conversation, in
# the session Rex brought back, its helper's window there as it was.
HB=$(R window new -s "$T" helper --focus=false -c "$AT/repo" --shell=none --json -- "$AT/bin/claude" --resume "$HS" | jq -r '.block_ids[0]')
waitfor '[ "$(told "$HB")" != "[]" ]' 100
OLD=$SID OLDT=$T OLDH=$(cat "$AT/pid.${HB#block:}")
kill "$server"
wait "$server" 2>/dev/null
serve
waitfor 'R api call server.status "{}" >/dev/null 2>&1' 100
if [ "$(sid)" != "$OLD" ]; then
	echo "SKIP restart: this Rex did not bring the session back"
else
	rm -f "$AT/args.${AGB#block:}"
	waitfor '[ "$(cat "$AT/pid.${HB#block:}")" != "$OLDH" ]' 100
	H=$(cat "$AT/pid.${HB#block:}")
	# wvr typed in the terminal Rex left where the thread's agent was, which
	# the agent then takes back. By its path: a login shell's PATH may put
	# the wvr installed first.
	R send -s "$OLDT" -b "$AGB" "cd $AT/repo && $AT/bin/wvr >$AT/restart.out 2>&1" >/dev/null
	R api call client.key "{\"session_id\":\"$OLDT\",\"block_id\":\"$AGB\",\"key\":{\"action\":\"press\",\"key\":\"enter\",\"mods\":\"\",\"text\":\"\",\"unshifted_codepoint\":13}}" >/dev/null
	waitfor '[ -n "$(sid)" ] && ! sid | grep -qx "$OLD"' 300
	SID=$(sid)
	waitfor '[ "$(threads)" = "$OLDT" ] && [ "$(windows "$OLDT")" = "01 Greeting · repo/main/2 helper/1" ]' 200
	AGB=$(block_at "$T" 1 1)
	waitfor '[ -f "$AT/args.${AGB#block:}" ]' 100
	ok "restart: home made again, the one Rex brought back gone; the thread back on its conversation in the session it had" \
		"$(sid | wc -l | tr -d ' ')|$([ "$SID" != "$OLD" ] && echo new)|$(windows)|$(windows "$T")|$(num "$AGB")|$(tr '\n' ' ' <"$AT/args.${AGB#block:}" 2>/dev/null)" \
		"1|new|home/1|01 Greeting · repo/main/2 helper/1|$AG|--resume $CONV " ||
		sed 's/^/  restart: /' "$AT/restart.out"
	ok "restart: a helper Rex started again runs on in its window" \
		"$([ "$H" != "$OLDH" ] && kill -0 "$H" 2>/dev/null && echo runs)|$(cat "$AT/pid.${HB#block:}")" "runs|$H"
	R window close -s "$T" "$(view "$T" | jq -r --arg b "$HB" '.windows[] | select([.layers[].blocks[].block_id] | index($b)) | .window_id')"
	waitfor '[ "$(windows "$T")" = "01 Greeting · repo/main/2" ]' 50
fi

# --- the form in its popup, as Alt N opens it (a floating layer made as
# wvr's makes one: wvr opens a popup only when an app is attached), its keys
# pressed as the app sends them: alt+enter is a new line of the task,
# shift+enter starts the thread in the background and says so where you are
FL=$(R api call session.new_layer "$(jq -nc --arg s "$SID" --arg w "$AT/bin/wvr" --arg d "$AT/repo" '{session_id: $s, bounds: [0.1, 0.1, 0.8, 0.8], focus: true,
	layout: {block: {flavor: "com.superlogical.terminal.shell", label: "weaver", options: {command: [$w, "new", "--here"], cwd: $d}}}}')" | jq -r '.block_ids[0]')
enter() { R api call client.key "{\"session_id\":\"$SID\",\"block_id\":\"$FL\",\"key\":{\"action\":\"press\",\"key\":\"enter\",\"mods\":\"$1\",\"text\":\"\",\"unshifted_codepoint\":13}}" >/dev/null; }
waitfor 'R capture -s "$SID" -b "$FL" 2>/dev/null | grep -q "BACKGROUND"' 50
R send -s "$SID" -b "$FL" 'second thread'
waitfor 'R capture -s "$SID" -b "$FL" 2>/dev/null | grep -q "task  second thread"' 50
enter alt
R send -s "$SID" -b "$FL" 'on two lines'
waitfor 'R capture -s "$SID" -b "$FL" 2>/dev/null | grep -q "  on two lines"' 50
enter shift
waitfor 'said | grep -q "in the background"' 150
SAID=$(said | grep -o 'weaver: started [^|]*') T2=$(threads | grep -vx "$T")
A2=$(num "$(block_at "$T2" 1 1)")
waitfor '[ -f "$SD/rex-${S}_$A2.thread" ]' 50
ok "form: a task of two lines, started in the background from its popup, which says so" \
	"$(windows "$T2")|$(jq -r .task "$SD/rex-${S}_$A2.thread")|$SAID" "02 second thread · repo/main/2|second thread
on two lines|weaver: started 02 second thread · repo/main in the background"

# --- a thread's own window closed by hand while a helper runs: the thread
# is closed as the board's x closes it, its session ending, helpers too
B2=$(block_at "$T2" 1 1)
waitfor '[ -f "$AT/pid.${B2#block:}" ]' 100
printf '%s' "$(ev SessionStart ',"source":"startup"')" | CLAUDE_PID=$(cat "$AT/pid.${B2#block:}") REX_SESSION=$T2 REX_BLOCK=$B2 wvr hook >/dev/null
R window new -s "$T2" helper --focus=false -c "$AT/repo" --shell=none -- sleep 600 >/dev/null
A2=$(num "$B2")
R window close -s "$T2" "$(view "$T2" | jq -r '.windows[0].window_id')"
waitfor '! kill -0 "$(cat "$AT/pid.${B2#block:}")" 2>/dev/null' 50
waitfor '[ -z "$(label "$T2")" ]' 50
ok "a thread's window closed by hand: its session ends, helper and all, the thread gone, not lost" \
	"$(label "$T2")|$(threads)|$([ -f "$SD/rex-${S}_$A2.thread" ] && echo kept)|$(held | wc -l | tr -d ' ')" "|$T||0"

# --- R (wvr restart): the agent again in its pane, on its conversation.
# A board refreshing meanwhile (wvr status, as a hook's push has every
# board do) finds its old agent gone and its new one not yet reported: the
# thread stays all the same.
T=$(threads)
AGB=$(block_at "$T" 1 1)
AG=$(num "$AGB")
waitfor '[ -f "$AT/pid.${AGB#block:}" ]' 50
APID=$(cat "$AT/pid.${AGB#block:}")
jq -nc --argjson p "$AG" --argjson pid "$APID" --argjson now "$(date +%s)" \
	'{pane: $p, agent: "claude", state: "idle", ts: $now, since: $now, seen: true, session_id: "conv-restart", turn: 1, pid: $pid}' >"$SD/rex-${S}_$AG.json"
REX_SESSION=$SID wvr restart --force "$AG" >"$AT/restart-agent.out" 2>&1
for _ in 1 2 3 4 5 6 7 8 9 10; do REX_SESSION=$SID wvr status >/dev/null 2>&1; sleep 0.1; done
NB=$(head -n 1 "$SD/rex/n/$AG")
waitfor '[ -f "$AT/args.${NB#block:}" ]' 50
ok "restart: the agent again in its pane on its conversation, its thread and session kept through a board's refresh" \
	"$(grep -c restarted "$AT/restart-agent.out")|$(threads | wc -l | tr -d ' ')|$([ -f "$SD/rex-${S}_$AG.thread" ] && echo thread)|$(tr '\n' ' ' <"$AT/args.${NB#block:}" 2>/dev/null)" \
	"1|1|thread|--resume conv-restart " || sed 's/^/  restart: /' "$AT/restart-agent.out"
# --- a review without a work item
(cd "$AT/repo" && REX_SESSION=$SID wvr new --agent claude --review --here --name Review 'inspect changes' >"$AT/review.out" 2>&1)
waitfor '[ -n "$(threads | grep -vx "$T")" ]'
RB=$(block_at "$(threads | grep -vx "$T")" 1 1)
waitfor '[ -f "$AT/args.${RB#block:}" ]'
ok "standalone Claude review carries the read-only rule and the task" \
	"$(grep -c 'change no files and make no commits' "$AT/args.${RB#block:}")|$(tail -1 "$AT/args.${RB#block:}")" "1|inspect changes"
REX_SESSION=$SID wvr close --yes "$(num "$RB")" >/dev/null 2>&1
waitfor '[ "$(threads)" = "$T" ]'
# --- a Codex review alongside Claude, held and resumed under the Claude default
export CODEX_HOME="$AT/selected profile"
mkdir -p "$CODEX_HOME"
wvr setup >"$AT/selected-setup.out" || exit 1
(cd "$AT/repo" && REX_SESSION=$SID wvr new --agent codex --review --here --name Review 'resume' >"$AT/codex.out" 2>&1)
waitfor '[ -n "$(threads | grep -vx "$T")" ]'
CT=$(threads | grep -vx "$T")
CB=$(block_at "$CT" 1 1)
waitfor '[ -f "$CODEX_HOME/args.${CB#block:}" ]'
CP=$(num "$CB")
waitfor 'grep -q codex-1 "$SD/rex-${S}_$CP.thread" 2>/dev/null'
ok "Codex starts read-only with its own ID, leaving the Claude conversation alone" \
	"$(tr '\n' ' ' <"$CODEX_HOME/args.${CB#block:}")|$(jq -r '.agent, .session_id' "$SD/rex-${S}_$CP.json" | paste -sd, -)|$(jq -r .session_id "$SD/rex-${S}_$AG.json")" \
	"--no-daemon --sandbox read-only -- resume |codex,codex-1|conv-restart"
REX_SESSION=$SID wvr hold "$CP" "review" >"$AT/codex-hold.out" 2>&1
waitfor '[ "$(threads)" = "$T" ]'
CODEX_HOME=$AT/codex REX_SESSION=$SID wvr resume codex-1 >"$AT/codex-resume.out" 2>&1
waitfor '[ -n "$(threads | grep -vx "$T")" ]'
CB=$(block_at "$(threads | grep -vx "$T")" 1 1)
waitfor '[ -f "$CODEX_HOME/args.${CB#block:}" ]'
ok "Codex resumes by ID in the original profile without repeating the task" "$(tr '\n' ' ' <"$CODEX_HOME/args.${CB#block:}")" \
	"--no-daemon --sandbox read-only resume codex-1 "
REX_SESSION=$SID wvr close --yes "$(num "$CB")" >/dev/null 2>&1
waitfor '[ "$(threads)" = "$T" ]'
# --- a newer weaver installed under the home board: it starts again in
# it, the same process, and follows Rex as before, with one rex events of
# its own: the old one ended with it, none left running or unreaped
BP=$(pgrep -f "^$AT/bin/wvr home$")
home=$(view | jq -r '.windows[0].layers[0].blocks[0].block_id')
board_fzf() { pgrep -P "$BP" -x fzf; }
before=$(board_fzf)
R send-key -s "$SID" -b "$home" ctrl+c
waitfor '[ -n "$(board_fzf)" ] && [ "$(board_fzf)" != "$before" ]'
R session rename "$T" after-interrupt >/dev/null
waitfor '[ "$(label "$T")" = "01 Greeting" ]' 100
ok "home: Ctrl+C restarts fzf and Rex label changes still reach the board" \
	"$([ -n "$before" ] && [ -n "$(board_fzf)" ] && [ "$(board_fzf)" != "$before" ] && echo restarted)|$(label "$T")" "restarted|01 Greeting"
# Replace the binary as install.sh does. Touching a running executable
# in place can cause macOS to kill subsequent launches.
rm -f "$SD/path"
cp "$AT/bin/wvr" "$AT/bin/.wvr.new" && mv -f "$AT/bin/.wvr.new" "$AT/bin/wvr" || exit 1
waitfor '[ "$(ps -o command= -p "$BP")" = "$AT/bin/wvr ls" ]' 150
# Its children, as ps lists them (pgrep leaves out the unreaped).
kids() { ps -A -o ppid=,stat=,command= | awk -v p="$BP" '$1 == p { $1 = ""; print substr($0, 2) }'; }
# Rex sends its rex events nothing from before it listens, and does not say
# when it does.
waitfor 'kids | grep -q "events --json"' 50
sleep 1
R session rename "$T" demo-helper >/dev/null
waitfor '[ "$(label "$T")" = "01 Greeting" ]' 50
ok "a newer weaver: the home board starts again in it, following Rex with one rex events, none left over" \
	"$(ps -o command= -p "$BP")|$(label "$T")|$(kids | grep -c 'events --json')|$(kids | grep -c '^Z')" "$AT/bin/wvr ls|01 Greeting|1|0" ||
	kids | sed 's/^/  child: /'
ok "a newer weaver: it notes home's PATH, as a home that starts afresh does" "$(grep -c "$AT/bin" "$SD/path" 2>/dev/null)" 1
# --- quit: the sessions end, the threads kept. Two, each with a helper
# slow to end (one that ignores a hangup), so Rex takes a while to destroy
# each session, and the home board looks as Rex says each one's blocks
# closed: a look that finds a thread's session gone keeps it as lost.
(cd "$AT/repo" && REX_SESSION=$SID wvr new --here 'second to quit' >"$AT/new-quit.out" 2>&1)
waitfor '[ "$(threads | wc -l | tr -d " ")" = 2 ]' 100
for t in $(threads); do
	b=$(block_at "$t" 1 1)
	waitfor '[ -f "$AT/pid.${b#block:}" ]' 100
	# Each its own conversation, as each agent's is: a lost thread is kept
	# by its conversation's id.
	printf '{"session_id":"quit-%s","transcript_path":"/dev/null","cwd":"%s","hook_event_name":"SessionStart","source":"startup"}' "${b#block:}" "$AT/repo" |
		CLAUDE_PID=$(cat "$AT/pid.${b#block:}") REX_SESSION=$t REX_BLOCK=$b wvr hook >/dev/null
	R window new -s "$t" slow --focus=false --shell=none -- sh -c "trap '' HUP TERM INT; sleep 3" >/dev/null
done
LOSTBEFORE=$(ls "$SD/lost" 2>/dev/null)
# One agent exits while the quit card is open in a different terminal.
QB=$(R run -s "$SID" --focus=false --shell=none --json -c "$AT" -- wvr quit | jq -r '.block_ids[0]')
waitfor 'R capture -s "$SID" -b "$QB" | grep -q "n keep"' || { echo "FAIL the quit card did not open"; exit 1; }
AGB=$(block_at "$T" 1 1)
QID=quit-${AGB#block:}
hookj "$(printf '{"session_id":"%s","transcript_path":"/dev/null","cwd":"%s","hook_event_name":"SessionEnd","reason":"prompt_input_exit"}' "$QID" "$AT/repo")"
R send -s "$T" -b "$AGB" $'exit\r'
waitfor 'board | grep -q exited' || { echo "FAIL the agent did not exit"; exit 1; }
R send -s "$SID" -b "$QB" y
waitfor '[ -z "$(sid)" ]' 100
# Kept, by its number: its record where it was, for the next start to
# take for lost, or a lost record the quit wrote, when a look saw its
# session gone; or both, the board ended between the two (the next start
# writes the same lost record, and removes the other).
kept() {
	{
		cat "$SD"/rex-"${S}"_*.thread 2>/dev/null | jq -r .num
		ls "$SD/lost" 2>/dev/null | grep -vxF "$LOSTBEFORE" | grep "^rex-${S}_" | while read -r f; do jq -r .thread.num "$SD/lost/$f"; done
	} | sort -u | wc -l | tr -d ' '
}
ok "quit: home and the threads' sessions have gone, both threads kept" \
	"$([ -z "$(sid)" ] && echo gone)|$(threads | wc -l | tr -d ' ')|$(kept)" "gone|0|2" ||
	{ ls "$SD"/rex-"${S}"_*.thread 2>/dev/null; ls "$SD/lost" | grep -vxF "$LOSTBEFORE"; } | sed 's/^/  kept: /'

wvr >"$AT/reopen.out" 2>&1
SID=$(sid)
waitfor 'grep -Fqx "$QID" "$AT"/args.*' 100
ok "quit: the agent that exited while the card was open resumes on its conversation" \
	"$(grep -Flx "$QID" "$AT"/args.* | wc -l | tr -d ' ')" "1"
REX_SESSION=$SID wvr quit --yes >/dev/null 2>&1
ok "quit --yes ends the reopened session" "$(sid)" ""

echo "-- $pass passed, $fail failed"
[ "$fail" -eq 0 ]
