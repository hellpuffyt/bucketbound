// Command bucketbound says which percentile alerts Prometheus cannot decide with the buckets you have.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const usage = `usage: bucketbound [--allow-guess] METRICS... RULES...

Says which percentile alerts your histogram buckets cannot decide.

  METRICS        text saved from /metrics or /federate, one file for each page
  RULES          Prometheus rule files or Kubernetes PrometheusRule manifests; every
                 file that ends in .yml, .yaml, .json or .rules is read as rules
  --allow-guess  print guesses, but do not fail because of them

Exit code: 0 every percentile alert is decided by its buckets, 1 at least one
is not, 2 something could not be read or checked.
`

func main() {
	args := os.Args[1:]
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Print(usage)
		return
	}
	info, err := os.Stdout.Stat()
	color := err == nil && info.Mode()&os.ModeCharDevice != 0 && os.Getenv("NO_COLOR") == ""
	code, err := run(args, color, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bucketbound:", clean(err.Error()))
	}
	os.Exit(code)
}

// clean makes text from a file safe to print: no colors, no cursor movement, no extra lines.
func clean(text string) string {
	var out strings.Builder
	for _, r := range text {
		if strconv.IsPrint(r) {
			out.WriteRune(r)
		} else {
			out.WriteString(strings.Trim(strconv.QuoteRuneToASCII(r), "'"))
		}
	}
	return out.String()
}

func run(args []string, color bool, out io.Writer) (int, error) {
	metrics := scrape{}
	var rules ruleSet
	var allowGuess bool
	pages, ruleFiles := 0, 0
	for _, arg := range args {
		if arg == "--allow-guess" {
			allowGuess = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return 2, fmt.Errorf("unknown option %s, see bucketbound --help", arg)
		}
		text, err := os.ReadFile(arg)
		if err != nil {
			return 2, err
		}
		if slices.Contains([]string{".yml", ".yaml", ".json", ".rules"}, filepath.Ext(arg)) {
			ruleFiles++
			err = rules.add(arg, text)
		} else {
			pages++
			err = metrics.add(text)
		}
		if err != nil {
			return 2, fmt.Errorf("%s: %w", arg, err)
		}
	}
	if pages == 0 || ruleFiles == 0 {
		return 2, errors.New("give at least one metrics file and one rule file, see bucketbound --help")
	}

	paint := func(code, text string) string {
		if !color {
			return text
		}
		return "\x1b[" + code + "m" + text + "\x1b[0m"
	}
	alerts := rules.percentileAlerts(metrics)
	var ok, guesses, dead, unchecked int
	var partlyDead, partlyUnchecked bool
	var ignored []string
	for _, a := range alerts {
		ignored = append(ignored, a.ignored...)
		if a.verdict == decided {
			ok++
			continue
		}
		fmt.Fprintf(out, "%s  %s\n", paint("2", clean(a.where)), paint("1", clean(a.name)))
		if a.title != "" {
			fmt.Fprintf(out, "  %s\n", a.title)
		}
		style := "31;1"
		switch a.verdict {
		case guess:
			style = "33;1"
			guesses++
			partlyDead = partlyDead || a.partlyDead
			partlyUnchecked = partlyUnchecked || a.partlyUnchecked
		case unknown:
			style = "2"
			unchecked++
		default:
			dead++
		}
		fmt.Fprintf(out, "  %s  %s\n\n", paint(style, a.result()), strings.ReplaceAll(a.reason, "\n", "\n  "))
	}
	if fixes := suggestions(alerts, rules.leMatchers()); len(fixes) > 0 {
		fmt.Fprintln(out, "Buckets that would decide these alerts:")
		for _, f := range fixes {
			fmt.Fprintf(out, "  %s\n    %s\n    %s\n", clean(f.metric), paint("32", f.buckets), paint("2", f.change))
		}
		fmt.Fprintln(out)
	}
	if rules.skipped > 0 {
		fmt.Fprintf(out, "YAML documents without rules skipped: %d.\n", rules.skipped)
	}
	if len(alerts) == 0 {
		fmt.Fprintf(out, "%d rules read, none compares a histogram_quantile with anything.\n", len(rules.rules))
		return 0, nil
	}
	fmt.Fprintf(out, "Percentile alerts: %d decided, %d not decided, %d not checked.\n", ok, guesses+dead, unchecked)
	if len(ignored) > 0 {
		slices.Sort(ignored)
		fmt.Fprintf(out, "Labels in the rules that the metrics files do not have were ignored: %s.\n",
			clean(strings.Join(slices.Compact(ignored), ", ")))
	}
	switch {
	case dead > 0, partlyDead, guesses > 0 && !allowGuess:
		return 1, nil
	case unchecked > 0, partlyUnchecked:
		return 2, nil
	}
	return 0, nil
}
