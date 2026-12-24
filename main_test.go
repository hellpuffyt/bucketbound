package main

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/prometheus/promql/parser"
)

var inf = math.Inf(1)

func TestJudgeAtTheEdges(t *testing.T) {
	for _, c := range []struct {
		l         layout
		op        parser.ItemType
		threshold float64
		want      verdict
	}{
		{layout{1, 10, inf}, parser.GTR, 1, decided},
		{layout{1, 10, inf}, parser.GTR, 10, never}, // the highest value is 10, and 10 > 10 is false
		{layout{1, 10, inf}, parser.GTE, 10, decided},
		{layout{1, 10, inf}, parser.LSS, 10, decided},
		{layout{1, 10, inf}, parser.LTE, 10, always},
		{layout{1, 10, inf}, parser.GTE, 11, never},
		{layout{1, 10, inf}, parser.LSS, 11, always},
		{layout{1, 10, inf}, parser.GTR, 0.5, guess}, // the first bucket starts at 0
		{layout{1, 10, inf}, parser.GTR, 0, decided},
		{layout{1, 10, inf}, parser.GTR, -1, always},
		{layout{-5, 10, inf}, parser.LSS, -6, never},
		{layout{-5, 10, inf}, parser.LSS, -5, never},
		{layout{-5, 10, inf}, parser.GTR, 0, guess},
		{layout{0.1, 0.15000000000000002, 1, inf}, parser.GTR, 0.15, decided}, // from a bucket helper
		{layout{1, 10}, parser.GTR, 1, unknown},                               // no +Inf
		{layout{inf}, parser.GTR, 1, never},
	} {
		if got, _ := judge(c.l, check{c.op, c.threshold}); got != c.want {
			t.Errorf("%v %s %g: got %s, want %s", c.l, c.op, c.threshold, got, c.want)
		}
	}
}

func TestImprove(t *testing.T) {
	gt := func(thresholds ...float64) (checks []check) {
		for _, x := range thresholds {
			checks = append(checks, check{parser.GTR, x})
		}
		return checks
	}
	for _, c := range []struct {
		name   string
		checks []check
		pinned []float64
		want   layout
	}{
		{"nearest bound moves", gt(0.3), nil, layout{0.1, 0.3, 0.5, 1, inf}},
		{"nearest is above", gt(0.45), nil, layout{0.1, 0.25, 0.45, 1, inf}},
		{"another alert needs the nearest", gt(0.25, 0.3), nil, layout{0.1, 0.25, 0.3, 0.5, 1, inf}},
		{"a selector needs the nearest", gt(0.3), []float64{0.25}, layout{0.1, 0.25, 0.3, 0.5, 1, inf}},
		{"the highest bound stays", gt(0.9), []float64{0.5}, layout{0.1, 0.25, 0.5, 0.9, 1, inf}},
		{"equal to the highest", gt(1), nil, layout{0.1, 0.25, 0.5, 1, 2, inf}},
		{"above the highest", gt(3), nil, layout{0.1, 0.25, 0.5, 1, 3, 6, inf}},
		{"nothing to do", gt(0.5), nil, layout{0.1, 0.25, 0.5, 1, inf}},
		{"cannot be solved", gt(-1), nil, layout{0.1, 0.25, 0.5, 1, inf}},
	} {
		before := layout{0.1, 0.25, 0.5, 1, inf}
		got, _ := improve(before, c.checks, func(b float64) bool { return slices.Contains(c.pinned, b) })
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
		if !slices.Equal(before, layout{0.1, 0.25, 0.5, 1, inf}) {
			t.Fatalf("%s: the input was changed to %v", c.name, before)
		}
	}
}

const metrics = `# TYPE x histogram
x_bucket{route="a",le="0.25"} 1
x_bucket{route="a",le="0.5"} 1
x_bucket{route="a",le="1.0"} 1
x_bucket{route="a",le="+Inf"} 1
x_bucket{route="b",le="0.3"} 1
x_bucket{route="b",le="1"} 1
x_bucket{route="b",le="+Inf"} 1
x_sum{route="a"} 1
x_count{route="a"} 1
`

// check runs the program on one expression, with some recording rules around it.
func runOn(t *testing.T, metrics, expr string) (int, string) {
	t.Helper()
	dir := t.TempDir()
	rules := `groups:
- name: test
  rules:
  - record: x:p99
    expr: histogram_quantile(0.99, sum by (le) (rate(x_bucket{route="a"}[5m])))
  - record: x:quantile
    labels: {quantile: "0.99"}
    expr: histogram_quantile(0.99, rate(x_bucket{route="a"}[5m]))
  - record: x:quantile
    labels: {quantile: "0.5"}
    expr: histogram_quantile(0.5, rate(x_bucket{route="b"}[5m]))
  - record: x:rate
    expr: sum by (le) (rate(x_bucket{route="a"}[5m]))
  - record: x:errors
    expr: sum(rate(errors[5m]))
  - record: loop
    expr: loop * 2
  - alert: Slow
    expr: ` + expr + "\n"
	write(t, dir, "metrics.txt", metrics)
	write(t, dir, "rules.yml", rules)
	var out strings.Builder
	code, err := run([]string{filepath.Join(dir, "metrics.txt"), filepath.Join(dir, "rules.yml")}, false, &out)
	if err != nil {
		t.Fatal(err)
	}
	return code, out.String()
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRules(t *testing.T) {
	const a = `rate(x_bucket{route="a"}[5m])`
	for expr, want := range map[string]struct {
		code int
		text string
	}{
		`histogram_quantile(0.99, ` + a + `) > 0.5`:                        {0, "1 decided, 0 not decided, 0 not checked"},
		`histogram_quantile(0.99, ` + a + `) > 0.3`:                        {1, "p99 of x > 0.3\n  GUESS  0.3 is inside the bucket from 0.25 to 0.5"},
		`0.3 < histogram_quantile(0.99, ` + a + `)`:                        {1, "p99 of x > 0.3\n  GUESS"},
		`1 > histogram_quantile(0.99, ` + a + `)`:                          {0, "1 decided"},
		`histogram_quantile(0.99, rate(x_bucket[5m])) > 0.5`:               {1, "from 0.3 to 1"},
		`1 >= histogram_quantile(0.99, ` + a + `)`:                         {1, "p99 of x <= 1\n  ALWAYS FIRES"},
		`histogram_quantile(0.99, ` + a + `) * 1000 > 300`:                 {1, "p99 of x > 0.3\n  GUESS"},
		`histogram_quantile(0.99, ` + a + `) / 60 > 1 / 120`:               {0, "1 decided"},
		`histogram_quantile(0.99, ` + a + `) > -(0.25 - 3 * 0.25)`:         {0, "1 decided"},
		`1000 * histogram_quantile(0.99, ` + a + `) > 499 + 1`:             {0, "1 decided"},
		`histogram_quantile(0.99, ` + a + `) > 1`:                          {1, "NEVER FIRES  The highest bucket is 1,"},
		`up > 0 and on() (max(histogram_quantile(0.99, ` + a + `)) > 0.3)`: {1, "GUESS"},
		`(histogram_quantile(0.99, ` + a + `) and up) > 0.3`:               {1, "GUESS"},
		`max_over_time(histogram_quantile(0.99, ` + a + `)[10m:]) > 0.3`:   {1, "GUESS"},
		`x:p99 > 0.3`:                            {1, "GUESS"},
		`max_over_time(x:p99[1h]) > 0.5`:         {0, "1 decided"},
		`x:quantile{quantile="0.99"} > 0.3`:      {1, "p99 of x > 0.3\n  GUESS"},
		`x:quantile{quantile="0.5"} > 0.3`:       {0, "1 decided"},
		`x:quantile > 0.3`:                       {1, "1 decided, 1 not decided"},
		`histogram_quantile(0.99, x:rate) > 0.3`: {1, "p99 of x > 0.3\n  GUESS"},
		`histogram_quantile(0.99, rate(x_bucket{route="b", job="api"}[5m])) > 0.3`:   {0, "1 decided"},
		`histogram_quantile(0.99, rate(x_bucket[5m])) > 0.3`:                         {1, "2 different bucket lists"},
		`histogram_quantile(0.99, rate({__name__="x_bucket", route="a"}[5m])) > 0.3`: {1, "GUESS"},
		`histogram_quantile(0.99, rate(x_bucket{route="c"}[5m])) > 0.3`:              {2, "No series of this metric"},
		`histogram_quantile(0.99, rate(y_bucket[5m])) > 0.3`:                         {2, "y_bucket is not in the metrics file"},
		`histogram_quantile(0.99, rate(x[5m])) > 0.3`:                                {2, "does not read a classic histogram"},
		`histogram_quantile(99, ` + a + `) > 0.3`:                                    {2, "not a number above 0"},
		`histogram_quantile(0.99, ` + a + `) > on() limit`:                           {2, "not compared with a fixed number"},
		`histogram_quantile(0.99, ` + a + `) == 0.3`:                                 {2, "Only >, >=, < and <= are checked"},
		`avg(histogram_quantile(0.99, ` + a + `)) > 0.3`:                             {2, "does not follow"},
		`histogram_quantile(0.99, ` + a + `) * -1 > 0.3`:                             {2, "does not follow"},
		`avg(x:p99) > 0.3`: {2, "does not follow"},
		`histogram_quantile(0.99, sum by (route) (rate(x_bucket{route="a"}[5m]))) > 0.5`:      {1, "NEVER FIRES  An aggregation drops the le label"},
		`histogram_quantile(0.99, sum without (le) (rate(x_bucket{route="a"}[5m]))) > 0.5`:    {1, "NEVER FIRES  An aggregation drops"},
		`histogram_quantile(0.99, sum without (route) (rate(x_bucket{route="a"}[5m]))) > 0.5`: {0, "1 decided"},
		`histogram_quantile(0.99, rate(x_bucket{route="a", job="other"}[5m])) > 0.5`:          {0, "were ignored: job."},
		`loop > 1`: {0, "none compares"},
		`up == 0`:  {0, "none compares"},
	} {
		if code, out := runOn(t, metrics, expr); code != want.code || !strings.Contains(out, want.text) {
			t.Errorf("%s\nexit %d, want %d with %q:\n%s", expr, code, want.code, want.text, out)
		}
	}
}

// One series stops at 10 and one at 20, so p99 > 15 can still fire for the second one.
func TestNeverNeedsEveryBucketList(t *testing.T) {
	const two = `y_bucket{i="a",le="10"} 0
y_bucket{i="a",le="+Inf"} 9
y_bucket{i="b",le="20"} 0
y_bucket{i="b",le="+Inf"} 9
`
	for expr, want := range map[string]string{
		`histogram_quantile(0.99, y_bucket) > 15`: "GUESS  The highest bucket is 10",
		`histogram_quantile(0.99, y_bucket) < 15`: "GUESS  The highest bucket is 10",
		`histogram_quantile(0.99, y_bucket) > 25`: "NEVER FIRES",
	} {
		if code, out := runOn(t, two, expr); code != 1 || !strings.Contains(out, want) {
			t.Errorf("%s: exit %d, want %q\n%s", expr, code, want, out)
		}
	}
	late := []float64{30, 30, 30}
	series := slices.Concat(observe(layout{10, inf}, late, "a"), observe(layout{20, inf}, late, "b"))
	if !fires(t, `histogram_quantile(0.99, sum by (le) (x_bucket)) > 15`, series) {
		t.Error("Prometheus does not fire on the sum")
	}
	if fires(t, `histogram_quantile(0.99, sum by (le) (x_bucket)) > 25`, series) {
		t.Error("Prometheus fires above both highest bounds")
	}
	if fires(t, `histogram_quantile(0.99, sum by (instance) (x_bucket)) > 0`, series) {
		t.Error("Prometheus finds a percentile without le")
	}
}

func TestSelectorPinsItsBound(t *testing.T) {
	expr := `histogram_quantile(0.99, rate(x_bucket{route="a"}[5m])) > 0.3 and on() x_bucket{route="a",le="0.25"} > 5`
	if _, out := runOn(t, metrics, expr); !strings.Contains(out, "0.25, 0.3, 0.5, 1\n    0.3 added") {
		t.Error(out)
	}
}

func TestOpenMetricsAndFederation(t *testing.T) {
	for name, text := range map[string]string{
		"OpenMetrics": "# TYPE x histogram\nx_bucket{le=\"0.25\"} 1\nx_bucket{le=\"0.5\"} 1 # {trace=\"a\"} 0.3\nx_bucket{le=\"+Inf\"} 1\nx_count 1\nx_sum 1\n# EOF\n",
		"federation":  "# TYPE x_bucket untyped\nx_bucket{instance=\"i\",le=\"0.25\"} 1 1700000000000\nx_bucket{instance=\"i\",le=\"0.5\"} 1 1700000000000\nx_bucket{instance=\"i\",le=\"+Inf\"} 1 1700000000000\n",
	} {
		if code, out := runOn(t, text, `histogram_quantile(0.9, x_bucket) > 0.3`); code != 1 || !strings.Contains(out, "from 0.25 to 0.5") {
			t.Errorf("%s: exit %d\n%s", name, code, out)
		}
	}
}

func TestKubernetesManifest(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "m", metrics)
	write(t, dir, "r.yml", `apiVersion: v1
kind: ConfigMap
---
apiVersion: monitoring.coreos.com/v1
kind: PrometheusRule
spec:
  groups:
  - name: g
    rules:
    - alert: A
      expr: &slow |
        histogram_quantile(0.99, rate(x_bucket{route="a"}[5m]))
        > 0.3
    - alert: B
      expr: *slow
`)
	var out strings.Builder
	code, err := run([]string{filepath.Join(dir, "m"), filepath.Join(dir, "r.yml")}, false, &out)
	if code != 1 || err != nil || !strings.Contains(out.String(), "0 decided, 2 not decided") {
		t.Errorf("exit %d, %v\n%s", code, err, out.String())
	}
}

func TestUnreadableInputIsNeverAPass(t *testing.T) {
	const rules = "groups: [{name: g, rules: [{alert: A, expr: up == 0}]}]"
	for name, c := range map[string][2]string{
		"metrics without buckets":  {"up 1\n", rules},
		"empty metrics":            {"", rules},
		"an error page as metrics": {"<html>login</html>\n", rules},
		"bad bound":                {"x_bucket{le=\"abc\"} 1\n", "groups: [{name: g, rules: [{alert: A, expr: 'histogram_quantile(0.9, x_bucket) > 1'}]}]"},
		"no rules":                 {metrics, "a: 1\n"},
		"empty rules":              {metrics, ""},
		"bad PromQL":               {metrics, "groups: [{name: g, rules: [{alert: A, expr: 'up =='}]}]"},
		"missing expression":       {metrics, "groups: [{name: g, rules: [{alert: A}]}]"},
		"Helm template":            {metrics, "groups:\n{{- range .Values.x }}\n"},
	} {
		dir := t.TempDir()
		write(t, dir, "m", c[0])
		write(t, dir, "r.yml", c[1])
		var out strings.Builder
		if code, _ := run([]string{filepath.Join(dir, "m"), filepath.Join(dir, "r.yml")}, false, &out); code != 2 {
			t.Errorf("%s: exit %d, want 2\n%s", name, code, out.String())
		}
	}
	if code, err := run([]string{"missing", "missing.yml"}, false, &strings.Builder{}); code != 2 || err == nil {
		t.Error("a missing file must be an error")
	}
}

func TestExamples(t *testing.T) {
	for _, name := range []string{"etcd", "argocd"} {
		want, err := os.ReadFile("examples/" + name + "-output.txt")
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		code, err := run([]string{"examples/" + name + "-metrics.txt", "examples/" + name + "-rules.yml"}, false, &out)
		if code != 1 || err != nil || out.String() != string(want) {
			t.Errorf("%s: exit %d, %v\n%s", name, code, err, out.String())
		}
	}
}
