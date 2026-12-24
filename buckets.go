package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/textparse"
	"github.com/prometheus/prometheus/promql/parser"
)

// layout is the sorted bucket bounds of one histogram, with +Inf last if it is there.
type layout []float64

func (l layout) finite() layout {
	if n := len(l); n > 0 && math.IsInf(l[n-1], 1) {
		return l[:n-1]
	}
	return l
}

// String breaks the line where it gets long, to fit the list of suggestions.
func (l layout) String() string {
	var text string
	width := 0
	for i, b := range l {
		if i > 0 {
			text += ","
			if width > 70 {
				text += "\n   "
				width = 0
			}
			text += " "
		}
		text += num(b)
		width += len(num(b)) + 2
	}
	return text
}

func num(f float64) string { return strconv.FormatFloat(f, 'g', 12, 64) }

// scrape holds every series that has an le label, by metric name.
type scrape map[string][]labels.Labels

func readScrape(text []byte) (scrape, error) {
	var p textparse.Parser
	if bytes.HasSuffix(bytes.TrimSpace(text), []byte("# EOF")) {
		p = textparse.NewOpenMetricsParser(text, labels.NewSymbolTable())
	} else {
		p = textparse.NewPromParser(text, labels.NewSymbolTable(), false)
	}
	found := scrape{}
	for {
		entry, err := p.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if entry != textparse.EntrySeries {
			continue
		}
		var series labels.Labels
		p.Labels(&series)
		if series.Has(labels.BucketLabel) {
			name := series.Get(labels.MetricName)
			found[name] = append(found[name], series)
		}
	}
	if len(found) == 0 {
		return nil, errors.New("no classic histogram buckets in this file")
	}
	return found, nil
}

// layouts returns the different bucket lists among the series that a selector can match.
func (s scrape) layouts(name string, matchers []*labels.Matcher) ([]layout, error) {
	groups := map[string]layout{}
series:
	for _, series := range s[name] {
		for _, m := range matchers {
			// A label that is not in the scrape is probably added by Prometheus, such as job.
			if m.Name != labels.MetricName && series.Has(m.Name) && !m.Matches(series.Get(m.Name)) {
				continue series
			}
		}
		bound, err := strconv.ParseFloat(series.Get(labels.BucketLabel), 64)
		if err != nil || math.IsNaN(bound) {
			return nil, fmt.Errorf("%s has a bucket le=%q, which is not a number", name, series.Get(labels.BucketLabel))
		}
		key := labels.NewBuilder(series).Del(labels.BucketLabel).Labels().String()
		groups[key] = append(groups[key], bound)
	}
	var different []layout
	for _, l := range groups {
		slices.Sort(l)
		l = slices.Compact(l)
		if !slices.ContainsFunc(different, func(o layout) bool { return slices.Equal(o, l) }) {
			different = append(different, l)
		}
	}
	slices.SortFunc(different, func(a, b layout) int { return slices.Compare(a, b) })
	return different, nil
}

type verdict int

const (
	decided verdict = iota
	unknown
	guess
	always
	never
)

func (v verdict) String() string {
	return [...]string{"DECIDED", "NOT CHECKED", "GUESS", "ALWAYS FIRES", "NEVER FIRES"}[v]
}

// check is one comparison of a percentile with a fixed number, in the unit of the histogram.
type check struct {
	op        parser.ItemType
	threshold float64
}

// same allows for bounds such as 0.15000000000000002, which bucket helpers produce.
func same(a, b float64) bool { return math.Abs(a-b) <= 1e-9*min(math.Abs(a), math.Abs(b)) }

// judge says whether the buckets l can decide c, and why not.
//
// histogram_quantile finds the bucket that holds the percentile and then draws a straight line
// through it. So it is right about which side of a bound the percentile is on, and only a guess
// inside a bucket. It never returns more than the highest finite bound.
func judge(l layout, c check) (verdict, string) {
	finite := l.finite()
	if len(finite) == len(l) || len(finite) == 0 {
		return never, "Prometheus needs a +Inf bucket and at least one other; without them the percentile is NaN."
	}
	t, top := c.threshold, finite[len(finite)-1]
	low := min(finite[0], 0) // Prometheus starts the first bucket at 0, if its bound is positive
	greater := c.op == parser.GTR || c.op == parser.GTE
	outside := func(fires bool, why string) (verdict, string) {
		if fires {
			return always, why
		}
		return never, why
	}
	switch {
	case t > top && !same(t, top), same(t, top) && (c.op == parser.GTR || c.op == parser.LTE):
		return outside(!greater, fmt.Sprintf("The highest bucket is %s, and Prometheus never reports a percentile above it.", num(top)))
	case t < low, t == low && low < 0 && (c.op == parser.GTE || c.op == parser.LSS):
		return outside(greater, fmt.Sprintf("Prometheus never reports a percentile below %s here.", num(low)))
	}
	for i, bound := range finite {
		if t == low || same(t, bound) {
			return decided, ""
		}
		if t < bound {
			if i > 0 {
				low = finite[i-1]
			}
			return guess, fmt.Sprintf("%s is inside the bucket from %s to %s. A real percentile anywhere\n"+
				"in that bucket can be reported on either side of %s.", num(t), num(low), num(bound), num(t))
		}
	}
	return decided, "" // t is the highest bound
}

type fix struct{ metric, buckets, change string }

// suggestions gives, for each bucket list with a problem, a list that decides every alert on it.
func suggestions(alerts []alert, pins map[string][]*labels.Matcher) []fix {
	type key struct{ metric, buckets string }
	var order []key
	on := map[key][]use{}
	for _, a := range alerts {
		for _, u := range a.uses {
			k := key{u.metric, u.layout.String()}
			if on[k] == nil {
				order = append(order, k)
			}
			on[k] = append(on[k], u)
		}
	}
	var fixes []fix
	for _, k := range order {
		var checks []check
		for _, u := range on[k] {
			checks = append(checks, u.check)
		}
		before := on[k][0].layout
		pinned := func(b float64) bool {
			return slices.ContainsFunc(pins[k.metric], func(m *labels.Matcher) bool {
				return m.Matches(num(b)) || m.Matches(labels.FormatOpenMetricsFloat(b))
			})
		}
		after, changes := improve(before, checks, pinned)
		if len(changes) > 0 {
			fixes = append(fixes, fix{k.metric, after.finite().String(), strings.Join(changes, "; ")})
		}
	}
	return fixes
}

// improve moves the nearest bound to each undecided threshold, or adds one if moving it would break
// another alert or a selector such as le="0.5".
func improve(l layout, checks []check, pinned func(float64) bool) (layout, []string) {
	if len(l.finite()) == len(l) {
		return l, nil // no +Inf bucket: the list itself is broken, so there is nothing to build on
	}
	var good, bad []check
	for _, c := range checks {
		if v, _ := judge(l, c); v == decided {
			good = append(good, c)
		} else {
			bad = append(bad, c)
		}
	}
	slices.SortStableFunc(bad, func(a, b check) int { return cmp.Compare(a.threshold, b.threshold) })
	var changes []string
	for _, c := range bad {
		t := c.threshold
		works := func(l layout) bool {
			return !slices.ContainsFunc(append(slices.Clone(good), c), func(c check) bool {
				v, _ := judge(l, c)
				return v != decided
			})
		}
		with := func(l layout, bounds ...float64) layout {
			l = slices.Clone(l)
			for _, b := range bounds {
				if !slices.ContainsFunc(l, func(old float64) bool { return same(b, old) }) {
					l = append(l, b)
				}
			}
			slices.Sort(l)
			return l
		}
		if works(l) { // an earlier change already solved it
			good = append(good, c)
			continue
		}
		if t <= 0 && l[0] > 0 {
			continue // durations are never below 0: the threshold is wrong, not the buckets
		}
		if v, _ := judge(l, c); v == guess {
			nearest, _ := slices.BinarySearch(l, t)
			if nearest > 0 && t-l[nearest-1] < l[nearest]-t {
				nearest--
			}
			// Never move the highest bound: that would lower the largest value Prometheus can report.
			if nearest < len(l.finite())-1 && !pinned(l[nearest]) {
				if candidate := with(slices.Delete(slices.Clone(l), nearest, nearest+1), t); works(candidate) {
					changes = append(changes, fmt.Sprintf("%s moved to %s", num(l[nearest]), num(t)))
					l = candidate
					good = append(good, c)
					continue
				}
			}
		}
		if candidate := with(l, t); works(candidate) {
			changes = append(changes, num(t)+" added")
			l = candidate
		} else if candidate := with(l, t, 2*t); works(candidate) {
			change := num(t) + " and " + num(2*t) + " added"
			if len(candidate) == len(l)+1 {
				change = num(2*t) + " added"
			}
			changes = append(changes, change)
			l = candidate
		} else {
			continue
		}
		good = append(good, c)
	}
	return l, changes
}
