package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/prometheus/promql/parser"
)

const alertOn = "groups:\n- name: g\n  rules:\n  - alert: A\n    expr: "

// runFiles writes the files to a new folder and runs the program on them, in the order of the names.
func runFiles(t *testing.T, files map[string]string, options ...string) (int, string) {
	t.Helper()
	t.Chdir(t.TempDir())
	var names []string
	for name, text := range files {
		write(t, ".", name, text)
		names = append(names, name)
	}
	slices.Sort(names)
	var out strings.Builder
	code, err := run(append(options, names...), false, &out)
	if err != nil {
		out.WriteString(err.Error())
	}
	return code, out.String()
}

const (
	pageA = "rpc_bucket{le=\"0.1\"} 0\nrpc_bucket{le=\"0.5\"} 9\nrpc_bucket{le=\"1\"} 9\nrpc_bucket{le=\"+Inf\"} 9\n"
	pageB = "rpc_bucket{le=\"0.25\"} 9\nrpc_bucket{le=\"2\"} 9\nrpc_bucket{le=\"+Inf\"} 9\n"
)

func TestSeveralServices(t *testing.T) {
	rules := alertOn + "histogram_quantile(0.9, sum by (le, job) (rate(rpc_bucket[5m]))) > 0.25\n"
	if code, out := runFiles(t, map[string]string{"a.txt": pageA, "b.txt": pageB, "r.yml": rules}); code != 1 || !strings.Contains(out, "from 0.1 to 0.5") {
		t.Errorf("two files: exit %d\n%s", code, out)
	}
	if code, out := runFiles(t, map[string]string{"ab.txt": pageA + pageB, "r.yml": rules}); code != 2 || !strings.Contains(out, "twice") {
		t.Errorf("joined pages: exit %d\n%s", code, out)
	}
}

func TestHighestBoundIsComparedExactly(t *testing.T) {
	for _, c := range []struct {
		top  float64
		c    check
		want verdict
	}{
		{0.7999999999999999, check{parser.GTE, 0.8}, never},
		{0.7999999999999999, check{parser.LSS, 0.8}, always},
		{0.15000000000000002, check{parser.GTR, 0.15}, decided},
		{0.15000000000000002, check{parser.LTE, 0.15}, decided},
	} {
		l := layout{0.1, c.top, inf}
		if got, _ := judge(l, c.c); got != c.want {
			t.Errorf("%v %s %v: got %s, want %s", c.top, c.c.op, c.c.threshold, got, c.want)
		}
		query := "histogram_quantile(0.9, x_bucket) " + c.c.op.String() + " " + num(c.c.threshold)
		late := fires(t, query, observe(l, []float64{5, 5}, "a"))
		early := fires(t, query, observe(l, []float64{0.05, 0.05}, "a"))
		if want := c.want == always || c.want == decided && c.c.op == parser.GTR; late != want {
			t.Errorf("%v %s: Prometheus says %t for late values", c.top, query, late)
		}
		if want := c.want == always || c.want == decided && c.c.op == parser.LTE; early != want {
			t.Errorf("%v %s: Prometheus says %t for early values", c.top, query, early)
		}
	}
}

func TestOutputCannotBeForged(t *testing.T) {
	name := `"A\e[2J\e]0;pwn\aB\nPercentile alerts: 9 decided, 0 not decided, 0 not checked."`
	rules := strings.Replace(alertOn, "alert: A", "alert: "+name, 1)
	for _, expr := range []string{
		`histogram_quantile(0.9, rpc_bucket) > 0.3`,
		`'histogram_quantile(0.9, {"a\nPercentile alerts: 9\u001b_bucket"}) > 0.3'`,
		`'histogram_quantile(0.9, rpc_bucket{"l\nPercentile alerts: 9\u001b"="x"}) > 0.3'`,
		`'{"a:\nPercentile alerts: 9\u001b"} > 0.3'`,
	} {
		_, out := runFiles(t, map[string]string{"a.txt": pageA, "r.yml": rules + expr + "\n"})
		if strings.ContainsAny(out, "\x1b\a") || strings.Count("\n"+out, "\nPercentile alerts:") != 1 {
			t.Errorf("%s:\n%q", expr, out)
		}
	}
}

// Each expression is something that bucketbound got wrong in a review.
func TestReviewFindings(t *testing.T) {
	const q = `histogram_quantile(0.5, rate(x_bucket{route="a"}[5m]))`
	for expr, want := range map[string]struct {
		code int
		text string
	}{
		// The usual way to query a native histogram.
		`histogram_quantile(0.99, sum by (job) (rate(nat[5m]))) > 2`: {2, "NOT CHECKED"},
		// The le label is lost, or the calculation is not a plain sum.
		`histogram_quantile(0.5, count by (route) (rate(x_bucket[5m]))) > 0.5`:                                      {2, "NOT CHECKED"},
		`histogram_quantile(0.5, sum by (route) (rate(x_bucket[5m])) / 5) > 0.5`:                                    {1, "An aggregation drops the le label"},
		`histogram_quantile(0.5, sum by (le) (rate(x_bucket{route="a"}[5m])) / 5) > 0.5`:                            {0, "1 decided"},
		`histogram_quantile(0.5, rate(x_bucket[5m]) / ignoring(le) group_left rate(x_bucket{le="+Inf"}[5m])) > 0.5`: {2, "NOT CHECKED"},
		`histogram_quantile(0.5, avg by (le) (rate(x_bucket[5m]))) > 1`:                                             {2, "NOT CHECKED"},
		`histogram_quantile(0.5, label_replace(rate(x_bucket{route="a"}[5m]), "le", "1", "route", "a")) > 0.5`:      {2, "NOT CHECKED"},
		`histogram_quantile(0.5, label_replace(rate(x_bucket{route="a"}[5m]), "r", "1", "route", "a")) > 0.5`:       {0, "1 decided"},
		// Nothing that was left out may look like a pass.
		`job:a:p > 30`:                                       {2, "job:a:p looks like a recorded metric, but no given file records it"},
		`x:quantile{quantile="0.95"} > 0.3`:                  {2, "No given file records x:quantile with these labels"},
		`histogram_quantile(0.9, job:x_bucket:rate) > 0.3`:   {2, "job:x_bucket:rate looks like a recorded metric"},
		`histogram_quantiles(x_bucket, "q", 0.5, 0.9) > 0.3`: {2, "NOT CHECKED"},
		`x:errors > 30`:                                      {0, "none compares"},
		// Only one part of the alert is dead.
		`up == 0 or ` + q + ` > 100`:          {1, "NEVER TRUE"},
		`up == 0 unless on() ` + q + ` > 100`: {1, "NEVER TRUE"},
		q + ` > bool 100`:                     {1, "NEVER TRUE"},
		`absent(` + q + ` > 100)`:             {1, "NEVER TRUE"},
		`up == 0 or ` + q + ` < 100`:          {1, "ALWAYS TRUE"},
		`(` + q + ` > 100)`:                   {1, "NEVER FIRES"},
		// Thresholds that no percentile can pass.
		q + ` > NaN`: {2, "NOT CHECKED"},
		q + ` < 0`:   {1, "NEVER FIRES"},
		q + ` <= 0`:  {1, "NEVER FIRES"},
		q + ` > 0`:   {0, "1 decided"},
		// A matcher on a recorded metric is not followed, so it is named.
		`histogram_quantile(0.5, x:rate{job="a"}) > 0.5`: {0, "were ignored: job."},
	} {
		if code, out := runOn(t, metrics, expr); code != want.code || !strings.Contains(out, want.text) {
			t.Errorf("%s\nexit %d, want %d with %q:\n%s", expr, code, want.code, want.text, out)
		}
	}
}

// vLLM has colons in the names of its own metrics.
func TestColonInOrdinaryMetric(t *testing.T) {
	// Only a /federate page has times, and what it shows can be recorded.
	page := "vllm:waiting 3\njob:a:p 12 1700000000000\n" + pageA
	for expr, want := range map[string]int{"vllm:waiting > 5": 0, "vllm:other > 5": 2, "job:a:p > 5": 2} {
		if code, out := runOn(t, page, expr); code != want {
			t.Errorf("%s: exit %d, want %d\n%s", expr, code, want, out)
		}
	}
	if _, out := runOn(t, page, `histogram_quantile(0.9, vllm:time_bucket) > 5`); !strings.Contains(out, "vllm:time_bucket is not in the metrics files") {
		t.Error(out)
	}
}

func TestIncompleteMetricsFile(t *testing.T) {
	cut := "x_bucket{le=\"0.25\"} 1\nx_bucket{le=\"0.5\"} 1\n"
	if code, out := runOn(t, cut, `histogram_quantile(0.9, x_bucket) > 0.3`); code != 2 || !strings.Contains(out, "no +Inf bucket") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestKubernetesList(t *testing.T) {
	list := `apiVersion: v1
kind: List
items:
- kind: PrometheusRule
  spec:
    groups:
    - name: g
      rules:
      - alert: InList
        expr: histogram_quantile(0.9, rpc_bucket) > 0.3
- kind: ConfigMap
`
	normal := alertOn + "up == 0\n"
	for name, text := range map[string]string{"alone": list, "after a normal document": normal + "---\n" + list} {
		code, out := runFiles(t, map[string]string{"a.txt": pageA, "r.yaml": text})
		if code != 1 || !strings.Contains(out, "InList") || !strings.Contains(out, "without rules skipped: 1") {
			t.Errorf("%s: exit %d\n%s", name, code, out)
		}
	}
}

func TestAllowGuess(t *testing.T) {
	for expr, want := range map[string]int{"> 0.3": 0, "> 5": 1, "< 5": 1, "> scalar(limit)": 2} {
		files := map[string]string{"a.txt": pageA, "r.yml": alertOn + "histogram_quantile(0.9, rpc_bucket) " + expr + "\n"}
		if code, out := runFiles(t, files, "--allow-guess"); code != want {
			t.Errorf("%s: exit %d, want %d\n%s", expr, code, want, out)
		}
	}
}

// The engine agrees with the verdicts above.
func TestReviewFindingsAgainstPrometheus(t *testing.T) {
	values := slices.Repeat([]float64{0.4}, 10)
	l := layout{0.25, 0.5, 1, inf}
	series := observe(l, values, "a")
	for query, want := range map[string]bool{
		`histogram_quantile(0.5, count by (instance) (x_bucket)) > 0`:   false,
		`histogram_quantile(0.5, sum by (instance) (x_bucket) / 5) > 0`: false,
		`histogram_quantile(0.5, sum by (le) (x_bucket) / 5) > 0.25`:    true,
		`histogram_quantile(0.5, x_bucket) > bool 100`:                  true,
		`absent(histogram_quantile(0.5, x_bucket) > 100)`:               true,
		`vector(1) or histogram_quantile(0.5, x_bucket) > 100`:          true,
		`histogram_quantile(0.5, x_bucket) <= 0`:                        false,
	} {
		if got := fires(t, query, series); got != want {
			t.Errorf("%s: Prometheus says %t", query, got)
		}
	}
}

// The findings of the second review.
func TestAllowGuessWithSeveralLists(t *testing.T) {
	const higher = "rpc_bucket{le=\"1\"} 9\nrpc_bucket{le=\"10\"} 9\nrpc_bucket{le=\"+Inf\"} 9\n"
	const cut = "rpc_bucket{le=\"0.2\"} 9\nrpc_bucket{le=\"1\"} 9\n"
	for name, c := range map[string]struct {
		other, threshold string
		code             int
		text             string
	}{
		"dead for one service":         {higher, "5", 1, "GUESS  The highest bucket is 1,"},
		"one list not checked":         {cut, "0.3", 2, "no +Inf bucket"},
		"dead, and one is not checked": {cut, "5", 1, "no +Inf bucket"},
		"only guesses":                 {pageB, "0.3", 0, "GUESS"},
	} {
		files := map[string]string{"a.txt": pageA, "b.txt": c.other,
			"r.yml": alertOn + "histogram_quantile(0.9, sum by (le, job) (rate(rpc_bucket[5m]))) > " + c.threshold + "\n"}
		if code, out := runFiles(t, files, "--allow-guess"); code != c.code || !strings.Contains(out, c.text) {
			t.Errorf("%s: exit %d, want %d with %q\n%s", name, code, c.code, c.text, out)
		}
	}
}

func TestSameBoundWrittenDifferently(t *testing.T) {
	page := func(bound string) string {
		return "rpc_bucket{le=\"0.1\"} 0\nrpc_bucket{le=\"" + bound + "\"} 9\nrpc_bucket{le=\"1\"} 9\nrpc_bucket{le=\"+Inf\"} 9\n"
	}
	rules := alertOn + "histogram_quantile(0.9, sum by (le) (rate(rpc_bucket[5m]))) > 0.15\n"
	for other, want := range map[string]int{"0.15": 1, "0.15000000000000002": 0} {
		files := map[string]string{"a.txt": page("0.15000000000000002"), "b.txt": strings.Replace(page(other), "0.1\"", "0.05\"", 1), "r.yml": rules}
		if code, out := runFiles(t, files); code != want {
			t.Errorf("%s: exit %d, want %d\n%s", other, code, want, out)
		}
	}
	early := slices.Repeat([]float64{0.12}, 10)
	series := slices.Concat(observe(layout{0.1, 0.15, 1, inf}, early, "a"), observe(layout{0.1, 0.15000000000000002, 1, inf}, early, "b"))
	if !fires(t, "histogram_quantile(0.9, sum by (le) (x_bucket)) > 0.15", series) {
		t.Error("Prometheus adds the two buckets up")
	}
}

func TestSkippedComparisons(t *testing.T) {
	const q = `histogram_quantile(0.5, rate(x_bucket{route="a"}[5m]))`
	for expr, want := range map[string]int{
		`'{__name__=~"job:.*:p99"} > 1'`:         2,
		`(job:unknown and ` + q + `) > 0.5`:      2,
		`(job:unknown * 2 and ` + q + `) > 0.5`:  2,
		`(` + q + ` and on() job:unknown) > 0.5`: 0, // the value is the percentile
	} {
		if code, out := runOn(t, metrics, expr); code != want || (want == 2) != strings.Contains(out, "NOT CHECKED") {
			t.Errorf("%s: exit %d, want %d\n%s", expr, code, want, out)
		}
	}
}
