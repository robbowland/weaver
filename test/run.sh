#!/bin/bash
# Run weaver's test suites. See Development in docs/guide.md.
set -u
unset CDPATH
HERE=$(cd -P "$(dirname "$0")" && pwd -P) || exit 1
failed=0
echo "=== go"
(cd "$HERE/.." && go vet ./... && go test ./...) || failed=$((failed + 1))
# The hook engine by its contract alone (no Rex needed): any build passes it.
echo "=== conformance"
python3 "$HERE/conformance/run.py" || failed=$((failed + 1))
rex_suites=(hooks.sh rex.sh)
if command -v rex >/dev/null; then
	for t in "${rex_suites[@]}"; do
		echo "=== $t"
		bash "$HERE/$t" || failed=$((failed + 1))
	done
else
	echo "SKIP ${rex_suites[*]} and a third of the Go tests (rex missing from PATH)"
fi
if [ $failed -gt 0 ]; then
	echo "Failed suites: $failed"
	exit 1
fi
echo "all selected suites passed"
