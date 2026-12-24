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

fault "> the highest bound counts as decided" buckets.go "t == top && (c.op == parser.GTR || c.op == parser.LTE)" "false"
fault ">= the highest bound counts as never" buckets.go "t == top && (c.op == parser.GTR || c.op == parser.LTE)" "t == top"
fault "the highest bound is rounded for >=" buckets.go "case t > top, " "case t > top && !same(t, top), "
fault "the highest bound is rounded for >" buckets.go "t == top && (" "same(t, top) && ("
fault "always and never swapped at the top" buckets.go "outside(!greater" "outside(greater"
fault "always and never swapped at the bottom" buckets.go "outside(greater, fmt" "outside(!greater, fmt"
fault "a first bound below 0 is ignored" buckets.go "low := min(finite[0], 0)" "low := 0 * finite[0]"
fault "below 0 counts as decided" buckets.go "t == 0 && !greater" "false"
fault "a threshold inside a bucket counts as decided" buckets.go "return guess, fmt" "return decided, fmt"
fault "infinity equals every number" buckets.go "min(math.Abs(a), math.Abs(b))" "math.Abs(b)"
fault "bounds must be equal to the last digit" buckets.go "return math.Abs(a-b) <= 1e-9*min(math.Abs(a), math.Abs(b))" "return a == b"
fault "an incomplete file is not noticed" buckets.go "if len(finite) == len(l) {
		return unknown" "if len(finite) == len(l) && false {
		return unknown"
fault "joined pages are not noticed" buckets.go "< len(h.bounds) {" "< 0 {"
fault "labels in the rule are ignored" buckets.go "case !m.Matches(h.labels.Get(m.Name)):" "case false:"
fault "an unknown label excludes a series" buckets.go "absent = append(absent, m.Name)" "continue histograms"
fault "a suggestion breaks another alert" buckets.go "append(slices.Clone(good), c)" "[]check{c}"
fault "a suggestion lowers the highest bound" buckets.go "nearest < len(l.finite())-1" "nearest < len(l.finite())"
fault "a suggestion removes a selected bound" buckets.go "&& !pinned(l[nearest])" ""
fault "the scale of a percentile is dropped" rules.go "threshold / p.scale" "threshold"
fault "a threshold on the left is not turned round" rules.go "parser.GTR: parser.LSS" "parser.GTR: parser.GTR"
fault "NaN is a fixed number" rules.go "!fixed || math.IsNaN(threshold)" "!fixed || false && math.IsNaN(threshold)"
fault "labels of recording rules are ignored" rules.go "return set && !m.Matches(value)" "return false && set && !m.Matches(value)"
fault "a calculation is skipped without a word" rules.go "if s.hasPercentile(e, seen) {" "if false {"
fault "histogram_quantiles is skipped" rules.go "|| n.Func.Name == \"histogram_quantiles\"" ""
fault "a missing recording rule is skipped" rules.go "strings.Contains(name, \":\") &&" "false &&"
fault "an ordinary metric with a colon is reported" rules.go "case inFile, " "case inFile && false, "
fault "a recorded metric in a federate page is skipped" buckets.go "time == nil &&" "(time == nil || true) &&"
fault "a recording rule with other labels is skipped" rules.go "case len(records) == 0 && slices" "case false && slices"
fault "only the first bucket list is judged" rules.go "range layouts {" "range layouts[:1] {"
fault "one bucket list is enough for never" rules.go "a.verdict = guess //" "_ = guess //"
fault "a dropped le label is not noticed" rules.go "== e.Without" "== e.Without && false"
fault "an average of buckets is followed" rules.go "if e.Op == parser.SUM {" "if e.Op == parser.SUM || e.Op == parser.AVG {"
fault "a count of buckets is followed" rules.go "if e.Op == parser.SUM {" "if e.Op == parser.SUM || e.Op == parser.COUNT {"
fault "a rewritten le label is followed" rules.go "ok && to.Val != labels.BucketLabel" "ok && to.Val != \"\""
fault "a part of an alert counts as the alert" rules.go "parser.Expr(b) != whole ||" ""
fault "bool counts as a condition" rules.go "b.ReturnBool ||" ""
fault "a Kubernetes List is skipped" rules.go "range d.Items" "range d.Items[:0]"
fault "skipped documents are not named" main.go "if rules.skipped > 0 {" "if false {"
fault "ignored labels are not named" main.go "if len(ignored) > 0 {" "if false {"
fault "an unchecked alert counts as a pass" main.go "case unchecked > 0, " "case false, "
fault "a dead alert passes with --allow-guess" main.go "case dead > 0, " "case dead > 0 && !allowGuess, "
fault "a guess fails with --allow-guess" main.go "guesses > 0 && !allowGuess" "guesses > 0 && (true || allowGuess)"
fault "a partly dead alert passes with --allow-guess" main.go "dead > 0, partlyDead, " "dead > 0, partlyDead && false, "
fault "a partly unchecked alert passes with --allow-guess" main.go "unchecked > 0, partlyUnchecked:" "unchecked > 0, partlyUnchecked && false:"
fault "a bound with other digits counts as the same" rules.go "len(slices.Compact(bounds)) <= 1" "len(bounds) >= 0"
fault "a pattern as metric name is skipped" rules.go "if name == \"\" {" "if name == \"-\" {"
fault "an unknown metric before and is skipped" rules.go "if why := s.missing(e, metrics, nil); why != \"\" {
			return nil, errors.New(why)
		}
		var all []percentile" "var all []percentile"
fault "control characters are printed" main.go "if strconv.IsPrint(r) {" "if true {"
fault "a file without rules counts as a pass" rules.go "if len(s.rules) == before" "if len(s.rules) < before"

echo "$((count - missed)) of $count faults caught"
[ "$missed" = 0 ]
