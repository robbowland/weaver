#!/bin/bash
# Go can report a passing package when it skipped the recovery test.
set -uo pipefail
unset CDPATH
cd -P "$(dirname "$0")/.." || exit 1
required=TestResumeKeepsTheHandoffUntilStateIsSaved
go test -count=1 -json -run "^${required}$" ./internal/wvr |
	jq --unbuffered -sj --arg test "$required" '
		(.[] | .Output // empty),
		if any(.[]; .Test == $test and .Action == "skip") then
			"FAIL required Rex test \($test) was skipped\n" | halt_error(1)
		elif any(.[]; .Test == $test and .Action == "pass") then empty
		else "FAIL no pass recorded for \($test)\n" | halt_error(1)
		end'
