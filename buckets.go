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

type histogram struct {
	labels labels.Labels // without le
	bounds layout
}

// scrape holds every histogram of the metrics files, by the name of its bucket series. Other metrics
// with a colon in the name are in it without histograms, to tell them from recorded metrics.
type scrape map[string][]*histogram

// add reads one metrics page. Series of different pages are never put together, because the pages
// of two services can have the same series.
func (s scrape) add(text []byte) error {
	var p textparse.Parser
	if bytes.HasSuffix(bytes.TrimSpace(text), []byte("# EOF")) {
		p = textparse.NewOpenMetricsParser(text, labels.NewSymbolTable())
	} else {
		p = textparse.NewPromParser(text, labels.NewSymbolTable(), false)
	}
	page := map[string]*histogram{}
	for {
		entry, err := p.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if entry != textparse.EntrySeries {
			continue
		}
		var series labels.Labels
		p.Labels(&series)
		name := series.Get(labels.MetricName)
		if !series.Has(labels.BucketLabel) {
			// Samples of a /federate page have a time, and there the metric can be a recorded one.
			if _, time, _ := p.Series(); time == nil && strings.Contains(name, ":") {
				s[name] = append(s[name], nil...)
			}
			continue
		}
		bound, err := strconv.ParseFloat(series.Get(labels.BucketLabel), 64)
		if err != nil || math.IsNaN(bound) {
			return fmt.Errorf("%s has a bucket le=%q, which is not a number", name, series.Get(labels.BucketLabel))
		}
		rest := labels.NewBuilder(series).Del(labels.BucketLabel).Labels()
		h := page[rest.String()]
		if h == nil {
			h = &histogram{labels: rest}
			page[rest.String()] = h
			s[name] = append(s[name], h)
		}
		h.bounds = append(h.bounds, bound)
	}
	if len(page) == 0 {
		return errors.New("no classic histogram buckets in this file")
	}
	for key, h := range page {
		slices.Sort(h.bounds)
		if len(slices.Compact(slices.Clone(h.bounds))) < len(h.bounds) {
			return fmt.Errorf("%s has the same bucket twice; if this file joins the pages of several services, give each page as its own file", key)
		}
	}
	return nil
}

// layouts returns the different bucket lists among the histograms that a selector can match, and the
// labels of the selector that some of these histograms do not have.
func (s scrape) layouts(v *parser.VectorSelector) (different []layout, ignored []string) {
histograms:
	for _, h := range s[metricName(v)] {
		var absent []string
		for _, m := range v.LabelMatchers {
			switch {
			case m.Name == labels.MetricName:
			case !h.labels.Has(m.Name):
				absent = append(absent, m.Name) // probably added by Prometheus, such as job
			case !m.Matches(h.labels.Get(m.Name)):
				continue histograms
			}
		}
		ignored = append(ignored, absent...)
		if !slices.ContainsFunc(different, func(l layout) bool { return slices.Equal(l, h.bounds) }) {
			different = append(different, h.bounds)
		}
	}
	slices.SortFunc(different, func(a, b layout) int { return slices.Compare(a, b) })
	return different, ignored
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

// same allows for bounds such as 0.15000000000000002, which bucket helpers produce. Do not use it for
// the highest bound: Prometheus reports exactly that number for everything above it.
func same(a, b float64) bool { return math.Abs(a-b) <= 1e-9*min(math.Abs(a), math.Abs(b)) }

// judge says whether the buckets l can decide c, and why not.
//
// histogram_quantile finds the bucket that holds the percentile and then draws a straight line
// through it. So it is right about which side of a bound the percentile is on, and only a guess
// inside a bucket. It never returns more than the highest finite bound.
func judge(l layout, c check) (verdict, string) {
	finite := l.finite()
	if len(finite) == len(l) {
		return unknown, "There is no +Inf bucket in the metrics file, so the file is probably incomplete."
	}
	if len(finite) == 0 {
		return never, "There is only a +Inf bucket. Prometheus needs one more to find a percentile."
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
	case t > top, t == top && (c.op == parser.GTR || c.op == parser.LTE):
		return outside(!greater, "The highest bucket is "+strconv.FormatFloat(top, 'g', -1, 64)+
			", and Prometheus never reports a percentile above it.")
	case finite[0] > 0 && t == 0 && !greater:
		return never, "Prometheus reports only percentiles above 0 with these buckets."
	case t < low, t == low && (c.op == parser.LSS || low < 0 && c.op == parser.GTE):
		return outside(greater, fmt.Sprintf("Prometheus never reports a percentile below %s with these buckets.", num(low)))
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
		return l, nil // incomplete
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
