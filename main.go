// Command bucketbound says which percentile alerts Prometheus cannot decide with the buckets you have.
package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

const usage = `usage: bucketbound METRICS RULES...

Says which percentile alerts your histogram buckets cannot decide.

  METRICS   text saved from a /metrics or /federate page
  RULES     Prometheus rule files, or Kubernetes PrometheusRule manifests

Exit code: 0 every percentile alert is decided by its buckets, 1 at least one
is not, 2 something could not be read or checked.
`

func main() {
	args := os.Args[1:]
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Print(usage)
		return
	}
	if len(args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	info, err := os.Stdout.Stat()
	color := err == nil && info.Mode()&os.ModeCharDevice != 0 && os.Getenv("NO_COLOR") == ""
	code, err := run(args[0], args[1:], color, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bucketbound:", err)
	}
	os.Exit(code)
}

func run(metrics string, files []string, color bool, out io.Writer) (int, error) {
	text, err := os.ReadFile(metrics)
	if err != nil {
		return 2, err
	}
	scrape, err := readScrape(text)
	if err != nil {
		return 2, fmt.Errorf("%s: %w", metrics, err)
	}
	var rules ruleSet
	for _, name := range files {
		text, err := os.ReadFile(name)
		if err != nil {
			return 2, err
		}
		if err := rules.add(name, text); err != nil {
			return 2, fmt.Errorf("%s: %w", name, err)
		}
	}

	paint := func(code, text string) string {
		if !color {
			return text
		}
		return "\x1b[" + code + "m" + text + "\x1b[0m"
	}
	alerts := rules.percentileAlerts(scrape)
	var ok, bad, unchecked int
	var ignored []string
	for _, a := range alerts {
		ignored = append(ignored, a.ignored...)
		if a.verdict == decided {
			ok++
			continue
		}
		fmt.Fprintf(out, "%s  %s\n", paint("2", a.where), paint("1", a.name))
		if a.title != "" {
			fmt.Fprintf(out, "  %s\n", a.title)
		}
		style := "31;1"
		switch a.verdict {
		case guess:
			style = "33;1"
			bad++
		case unknown:
			style = "2"
			unchecked++
		default:
			bad++
		}
		fmt.Fprintf(out, "  %s  %s\n\n", paint(style, a.verdict.String()), strings.ReplaceAll(a.reason, "\n", "\n  "))
	}
	if fixes := suggestions(alerts, rules.leMatchers()); len(fixes) > 0 {
		fmt.Fprintln(out, "Buckets that would decide these alerts:")
		for _, f := range fixes {
			fmt.Fprintf(out, "  %s\n    %s\n    %s\n", f.metric, paint("32", f.buckets), paint("2", f.change))
		}
		fmt.Fprintln(out)
	}
	if len(alerts) == 0 {
		fmt.Fprintf(out, "%d rules read, none compares a histogram_quantile with anything.\n", len(rules.rules))
		return 0, nil
	}
	fmt.Fprintf(out, "Percentile alerts: %d decided, %d not decided, %d not checked.\n", ok, bad, unchecked)
	if len(ignored) > 0 {
		slices.Sort(ignored)
		fmt.Fprintf(out, "Labels in the rules were ignored, because the metrics file does not have them: %s.\n",
			strings.Join(slices.Compact(ignored), ", "))
	}
	switch {
	case bad > 0:
		return 1, nil
	case unchecked > 0:
		return 2, nil
	}
	return 0, nil
}
