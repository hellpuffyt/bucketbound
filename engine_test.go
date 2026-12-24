package main

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/prometheus/prometheus/tsdb/chunks"
	"github.com/prometheus/prometheus/util/annotations"
)

// These tests run the query engine of Prometheus itself on data whose real percentile is known.

type seriesList struct {
	series []storage.Series
	next   int
}

func (s *seriesList) Next() bool                        { s.next++; return s.next <= len(s.series) }
func (s *seriesList) At() storage.Series                { return s.series[s.next-1] }
func (s *seriesList) Err() error                        { return nil }
func (s *seriesList) Warnings() annotations.Annotations { return nil }

var engine = promql.NewEngine(promql.EngineOpts{
	MaxSamples: 1e6, Timeout: time.Minute, Parser: parser.NewParser(parser.Options{}),
})

// sample is one number at time 0.
type sample struct {
	chunks.Sample
	value float64
}

func (s sample) T() int64                 { return 0 }
func (s sample) ST() int64                { return 0 }
func (s sample) F() float64               { return s.value }
func (s sample) Type() chunkenc.ValueType { return chunkenc.ValFloat }

// histogram counts the values into buckets, the way a client library does.
func histogram(l layout, values []float64, instance string) []storage.Series {
	var series []storage.Series
	for _, bound := range l {
		count := 0
		for _, v := range values {
			if v <= bound {
				count++
			}
		}
		series = append(series, storage.NewListSeries(
			labels.FromStrings(labels.MetricName, "x_bucket", "instance", instance, "le", labels.FormatOpenMetricsFloat(bound)),
			[]chunks.Sample{sample{value: float64(count)}}))
	}
	return series
}

func fires(t *testing.T, query string, series []storage.Series) bool {
	t.Helper()
	db := &storage.MockQueryable{MockQuerier: &storage.MockQuerier{
		SelectMockFunction: func(bool, *storage.SelectHints, ...*labels.Matcher) storage.SeriesSet {
			return &seriesList{series: series}
		},
	}}
	q, err := engine.NewInstantQuery(context.Background(), db, nil, query, time.UnixMilli(0))
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	result := q.Exec(context.Background())
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	vector, err := result.Vector()
	if err != nil {
		t.Fatal(err)
	}
	return len(vector) > 0
}

func compare(v float64, c check) bool {
	switch c.op {
	case parser.GTR:
		return v > c.threshold
	case parser.GTE:
		return v >= c.threshold
	case parser.LSS:
		return v < c.threshold
	default:
		return v <= c.threshold
	}
}

// real returns the smallest value that has at least q of all values at or below it.
func real(q float64, values []float64) float64 {
	sorted := slices.Clone(values)
	sort.Float64s(sorted)
	i := sort.Search(len(sorted), func(i int) bool { return float64(i+1) >= q*float64(len(sorted)) })
	return sorted[i]
}

func randomLayout(r *rand.Rand) layout {
	set := map[float64]bool{}
	for range 1 + r.IntN(7) {
		b := float64(1+r.IntN(60)) / 4
		if r.IntN(8) == 0 {
			b = -b
		}
		set[b] = true
	}
	var l layout
	for b := range set {
		l = append(l, b)
	}
	slices.Sort(l)
	return append(l, math.Inf(1))
}

var operators = []parser.ItemType{parser.GTR, parser.GTE, parser.LSS, parser.LTE}

func TestVerdictsAgainstPrometheus(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	seen := map[verdict]int{}
	for range 6000 {
		l := randomLayout(r)
		finite := l.finite()
		c := check{operators[r.IntN(4)], float64(r.IntN(72)-4) / 4}
		if r.IntN(2) == 0 {
			c.threshold = finite[r.IntN(len(finite))]
		}
		q := []float64{0.5, 0.9, 0.95, 0.99, 1}[r.IntN(5)]
		query := fmt.Sprintf("histogram_quantile(%g, x_bucket) %s %g", q, c.op, c.threshold)

		low := 0.0 // Prometheus assumes that a histogram with a positive first bound has no negative values
		if finite[0] <= 0 {
			low = finite[0] - 3
		}
		values := make([]float64, 1+r.IntN(40))
		for i := range values {
			values[i] = low + math.Ceil(r.Float64()*64)/4
		}
		got := fires(t, query, histogram(l, values, "a"))
		want := compare(real(q, values), c)
		v, _ := judge(l, c)
		seen[v]++
		switch v {
		case decided:
			if tie(values, q, c) {
				continue
			}
			if got != want {
				t.Fatalf("%s with %v on %v: judged decided, Prometheus says %t, the data say %t", query, l, values, got, want)
			}
		case always, never:
			if got != (v == always) {
				t.Fatalf("%s with %v on %v: judged %s, Prometheus says %t", query, l, values, v, got)
			}
		case guess:
			// Put every value in the bucket of the threshold, first just below and then just above it.
			i, _ := slices.BinarySearch(l, c.threshold)
			below := []float64{c.threshold - 1e-6, c.threshold - 1e-6}
			above := []float64{l[i], l[i]}
			a, b := fires(t, query, histogram(l, below, "a")), fires(t, query, histogram(l, above, "a"))
			if a != b || compare(below[0], c) == compare(above[0], c) {
				t.Fatalf("%s with %v: judged a guess, but Prometheus can tell the two sides apart", query, l)
			}
		}
	}
	for _, v := range []verdict{decided, guess, always, never} {
		if seen[v] < 100 {
			t.Errorf("only %d cases were %s", seen[v], v)
		}
	}
	t.Log(seen)
}

// tie: buckets cannot tell "equal to the bound" from "a little below it", so >= and < can differ
// from the data when the percentile is exactly the threshold, or its rank is the last one of the
// bucket below. See docs/limits.md.
func tie(values []float64, q float64, c check) bool {
	if c.op == parser.GTR || c.op == parser.LTE {
		return false
	}
	count := 0
	for _, v := range values {
		if v <= c.threshold {
			count++
		}
	}
	return real(q, values) == c.threshold || float64(count) == q*float64(len(values))
}

// A threshold that is a bound in every bucket list is still decided after sum by (le).
func TestDifferentBucketListsAddedUp(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 1500 {
		threshold := 5.125
		var values []float64
		var series []storage.Series
		for _, instance := range []string{"a", "b"} {
			l := layout{threshold, 30, math.Inf(1)}
			for range r.IntN(4) {
				l = append(l, float64(1+r.IntN(29)))
			}
			slices.Sort(l)
			l = slices.Compact(l)
			own := make([]float64, 1+r.IntN(30))
			for i := range own {
				own[i] = r.Float64() * 12
			}
			values = append(values, own...)
			series = append(series, histogram(l, own, instance)...)
		}
		got := fires(t, "histogram_quantile(0.9, sum by (le) (x_bucket)) > 5.125", series)
		if want := real(0.9, values) > threshold; got != want {
			t.Fatalf("Prometheus says %t, the data say %t: %v", got, want, series)
		}
	}
}

func TestSuggestionsAgainstPrometheus(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	improved := 0
	for range 1500 {
		l := randomLayout(r)
		if l[0] <= 0 {
			continue
		}
		c := check{operators[r.IntN(4)], float64(1+r.IntN(72)) / 4}
		after, changes := improve(l, []check{c}, func(float64) bool { return false })
		if len(changes) == 0 {
			continue
		}
		improved++
		if top, was := after.finite(), l.finite(); top[len(top)-1] < was[len(was)-1] {
			t.Fatalf("%v became %v: the highest bucket went down", l, after)
		}
		query := fmt.Sprintf("histogram_quantile(0.9, x_bucket) %s %g", c.op, c.threshold)
		for range 5 {
			values := make([]float64, 1+r.IntN(40))
			for i := range values {
				values[i] = r.Float64() * 20
			}
			if tie(values, 0.9, c) {
				continue
			}
			if got, want := fires(t, query, histogram(after, values, "a")), compare(real(0.9, values), c); got != want {
				t.Fatalf("%s with the suggested %v on %v: Prometheus says %t, the data say %t", query, after, values, got, want)
			}
		}
	}
	if improved < 500 {
		t.Errorf("only %d suggestions were tried", improved)
	}
}

// The two cases in the README, with the first two bucket lists of examples/etcd-metrics.txt.
func TestReadmeNumbers(t *testing.T) {
	grpc := layout{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, inf}
	fsync := layout{0.001, 0.002, 0.004, 0.008, 0.016, 0.032, 0.064, 0.128, 0.256, 0.512, 1.024, 2.048, 4.096, 8.192, inf}
	slow := slices.Concat(slices.Repeat([]float64{0.05}, 988), slices.Repeat([]float64{0.24}, 12))
	steady := slices.Repeat([]float64{0.26}, 1000)
	for _, c := range []struct {
		l              layout
		values         []float64
		reported, real float64
	}{
		{grpc, slow, 0.125, 0.24},
		{fsync, steady, 0.50944, 0.26},
	} {
		series := histogram(c.l, c.values, "a")
		if !fires(t, fmt.Sprintf("abs(histogram_quantile(0.99, x_bucket) - %g) < 1e-9", c.reported), series) {
			t.Errorf("Prometheus does not report %g", c.reported)
		}
		if got := real(0.99, c.values); got != c.real {
			t.Errorf("the real p99 is %g, not %g", got, c.real)
		}
	}
}
