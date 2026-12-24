#!/bin/sh
# Puts one deliberate fault at a time into a copy of the source and checks that the tests notice.
set -eu
cd "$(dirname "$0")/.."
copy=$(mktemp -d)
trap 'rm -r "$copy"' EXIT
missed=0 count=0

fault() { # name, file, text, replacement
	cp ./*.go go.mod go.sum "$copy"
	cp -R examples "$copy"
	FROM=$3 TO=$4 perl -0pi -e 's/\Q$ENV{FROM}\E/$ENV{TO}/ or die "fault not applied\n"' "$copy/$2"
	if ! (cd "$copy" && go vet . >/dev/null 2>&1); then
		echo "BROKEN  $1: does not compile"
		missed=$((missed + 1))
	elif (cd "$copy" && go test . >/dev/null 2>&1); then
		echo "MISSED  $1"
		missed=$((missed + 1))
	else
		echo "caught  $1"
	fi
	count=$((count + 1))
}

fault "> the highest bound counts as decided" buckets.go "c.op == parser.GTR || c.op == parser.LTE)" "false)"
fault ">= the highest bound counts as never" buckets.go "(c.op == parser.GTR || c.op == parser.LTE)" "true"
fault "always and never swapped at the top" buckets.go "outside(!greater" "outside(greater"
fault "always and never swapped at the bottom" buckets.go "outside(greater, fmt.Sprintf(\"Prometheus never reports a percentile below" "outside(!greater, fmt.Sprintf(\"Prometheus never reports a percentile below"
fault "a first bound below 0 is ignored" buckets.go "low := min(finite[0], 0)" "low := 0 * finite[0]"
fault "a threshold inside a bucket counts as decided" buckets.go "return guess, fmt" "return decided, fmt"
fault "infinity equals every number" buckets.go "min(math.Abs(a), math.Abs(b))" "math.Abs(b)"
fault "bounds must be equal to the last digit" buckets.go "return math.Abs(a-b) <= 1e-9*min(math.Abs(a), math.Abs(b))" "return a == b"
fault "a missing +Inf bucket is not noticed" buckets.go "len(finite) == len(l) || len(finite) == 0" "len(finite) == 0"
fault "labels in the rule are ignored" buckets.go "!m.Matches(series.Get(m.Name))" "false"
fault "an unknown label excludes a series" buckets.go "&& series.Has(m.Name) &&" "&&"
fault "a suggestion breaks another alert" buckets.go "append(slices.Clone(good), c)" "[]check{c}"
fault "a suggestion lowers the highest bound" buckets.go "nearest < len(l.finite())-1" "nearest < len(l.finite())"
fault "a suggestion removes a selected bound" buckets.go "&& !pinned(l[nearest])" ""
fault "the scale of a percentile is dropped" rules.go "threshold / p.scale" "threshold"
fault "a threshold on the left is not turned round" rules.go "parser.GTR: parser.LSS" "parser.GTR: parser.GTR"
fault "labels of recording rules are ignored" rules.go "return set && !m.Matches(value)" "return false && set && !m.Matches(value)"
fault "a calculation is skipped without a word" rules.go "if s.hasPercentile(e, seen) {" "if false {"
fault "only the first bucket list is judged" rules.go "range layouts {" "range layouts[:1] {"
fault "an unchecked alert counts as a pass" main.go "case unchecked > 0:" "case false:"
fault "a file without rules counts as a pass" rules.go "if count == 0" "if false"
fault "one bucket list is enough for never" rules.go "if !agree {" "if false {"
fault "a dropped le label is not noticed" rules.go "== e.Without {" "== e.Without && false {"
fault "ignored labels are not named" main.go "if len(ignored) > 0 {" "if false {"

echo "$((count - missed)) of $count faults caught"
[ "$missed" = 0 ]
