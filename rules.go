package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"go.yaml.in/yaml/v3"
)

type rule struct {
	where, name string
	record      bool
	labels      map[string]string
	expr        parser.Expr
}

type ruleSet struct {
	rules   []rule
	skipped int // YAML documents and list items without rules
}

// add reads a Prometheus rule file. In a Kubernetes PrometheusRule the groups are under spec, and
// kubectl prints several of them as a List.
func (s *ruleSet) add(file string, text []byte) error {
	type groups []struct {
		Rules []struct {
			Alert, Record string
			Expr          yaml.Node
			Labels        map[string]string
		}
	}
	type document struct {
		Groups groups
		Spec   struct{ Groups groups }
		Items  []struct {
			Spec struct{ Groups groups }
		}
	}
	promql := parser.NewParser(parser.Options{EnableExperimentalFunctions: true, EnableBinopFillModifiers: true})
	before := len(s.rules)
	read := func(all groups) error {
		start := len(s.rules)
		for _, group := range all {
			for _, r := range group.Rules {
				if r.Expr.Alias != nil {
					r.Expr = *r.Expr.Alias
				}
				expr, err := promql.ParseExpr(r.Expr.Value)
				if err != nil {
					return fmt.Errorf("line %d: %w", r.Expr.Line, err)
				}
				s.rules = append(s.rules, rule{
					where: fmt.Sprintf("%s:%d", file, r.Expr.Line), name: r.Alert + r.Record,
					record: r.Record != "", labels: r.Labels, expr: expr,
				})
			}
		}
		if len(s.rules) == start {
			s.skipped++
		}
		return nil
	}
	for documents := yaml.NewDecoder(bytes.NewReader(text)); ; {
		var d document
		if err := documents.Decode(&d); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		if len(d.Items) == 0 {
			if err := read(append(d.Groups, d.Spec.Groups...)); err != nil {
				return err
			}
		}
		for _, item := range d.Items {
			if err := read(item.Spec.Groups); err != nil {
				return err
			}
		}
	}
	if len(s.rules) == before {
		return errors.New("no rules in this file")
	}
	return nil
}

// recorded returns the recording rules that can produce the series a selector asks for.
func (s *ruleSet) recorded(v *parser.VectorSelector) []rule {
	var found []rule
	for _, r := range s.rules {
		if r.record && r.name == metricName(v) && !slices.ContainsFunc(v.LabelMatchers, func(m *labels.Matcher) bool {
			value, set := r.labels[m.Name]
			return set && !m.Matches(value)
		}) {
			found = append(found, r)
		}
	}
	return found
}

func metricName(v *parser.VectorSelector) string {
	for _, m := range v.LabelMatchers {
		if m.Name == labels.MetricName && m.Type == labels.MatchEqual {
			return m.Value
		}
	}
	return v.Name
}

// source is a selector of bucket series. lost means that an aggregation removes its le label.
type source struct {
	selector *parser.VectorSelector
	lost     bool
}

var errCalculation = errors.New("The buckets go through a calculation that bucketbound does not follow.")

// buckets finds the series that the second argument of histogram_quantile takes its buckets from. It
// follows only what keeps cumulative bucket counts intact, such as rate and sum. Everything else is
// an error, because Prometheus can then report values that have nothing to do with the bounds.
func (s *ruleSet) buckets(e parser.Expr, metrics scrape, seen []string) ([]source, error) {
	switch e := e.(type) {
	case *parser.ParenExpr:
		return s.buckets(e.Expr, metrics, seen)
	case *parser.SubqueryExpr:
		return s.buckets(e.Expr, metrics, seen)
	case *parser.MatrixSelector:
		return s.buckets(e.VectorSelector, metrics, seen)
	case *parser.VectorSelector:
		name := metricName(e)
		if slices.ContainsFunc(e.LabelMatchers, func(m *labels.Matcher) bool { return m.Name == labels.BucketLabel }) {
			return nil, errCalculation
		}
		if metrics[name] != nil {
			return []source{{selector: e}}, nil
		}
		records := s.recorded(e)
		if len(records) == 0 && strings.HasSuffix(name, "_bucket") {
			return nil, errors.New(clean(name) + " is not in the metrics files.")
		}
		if why := s.missing(e, metrics, nil); why != "" {
			return nil, errors.New(why)
		}
		if len(records) == 0 || slices.Contains(seen, name) {
			return nil, errors.New("It does not read a classic histogram, whose series end in _bucket.")
		}
		var all []source
		for _, r := range records {
			found, err := s.buckets(r.expr, metrics, append(slices.Clone(seen), name))
			if err != nil {
				return nil, err
			}
			all = append(all, found...)
		}
		return all, nil
	case *parser.Call:
		switch e.Func.Name {
		case "rate", "irate", "increase", "delta", "idelta", "sum_over_time", "avg_over_time", "last_over_time":
			return s.buckets(e.Args[0], metrics, seen)
		case "label_replace", "label_join":
			if to, ok := e.Args[1].(*parser.StringLiteral); ok && to.Val != labels.BucketLabel {
				return s.buckets(e.Args[0], metrics, seen)
			}
		}
	case *parser.AggregateExpr:
		if e.Op == parser.SUM {
			all, err := s.buckets(e.Expr, metrics, seen)
			for i := range all {
				all[i].lost = all[i].lost || slices.Contains(e.Grouping, labels.BucketLabel) == e.Without
			}
			return all, err
		}
	case *parser.BinaryExpr:
		if factor, ok := constant(e.RHS); ok && factor > 0 && (e.Op == parser.MUL || e.Op == parser.DIV) {
			return s.buckets(e.LHS, metrics, seen)
		}
		if factor, ok := constant(e.LHS); ok && factor > 0 && e.Op == parser.MUL {
			return s.buckets(e.RHS, metrics, seen)
		}
	}
	return nil, errCalculation
}

// missing names a recorded metric in e whose recording rule is not in the given files, so that e could
// be a percentile without anyone knowing. By convention, only recorded metrics have a colon in the name.
func (s *ruleSet) missing(e parser.Expr, metrics scrape, seen []string) (why string) {
	parser.Inspect(e, func(n parser.Node, _ []parser.Node) error {
		v, ok := n.(*parser.VectorSelector)
		if !ok || why != "" {
			return nil
		}
		name := metricName(v)
		if name == "" {
			why = "The metric name is not fixed, so bucketbound cannot know what is read."
			return nil
		}
		sameName := func(r rule) bool { return r.record && r.name == name }
		records := s.recorded(v)
		_, inFile := metrics[name]
		switch {
		case inFile, slices.Contains(seen, name):
		case strings.Contains(name, ":") && !slices.ContainsFunc(s.rules, sameName):
			why = clean(name) + " looks like a recorded metric, but no given file records it."
		case len(records) == 0 && slices.ContainsFunc(s.rules, func(r rule) bool {
			return sameName(r) && s.hasPercentile(r.expr, []string{name})
		}):
			why = "No given file records " + clean(name) + " with these labels."
		}
		for _, r := range records {
			if why == "" && !slices.Contains(seen, name) {
				why = s.missing(r.expr, metrics, append(slices.Clone(seen), name))
			}
		}
		return nil
	})
	return why
}

// percentile is one histogram_quantile call whose result is multiplied by scale.
type percentile struct {
	call  *parser.Call
	scale float64
}

// percentiles finds the histogram_quantile calls that e takes its values from. The error says why
// e cannot be followed. No calls and no error means that e has nothing to do with percentiles.
func (s *ruleSet) percentiles(e parser.Expr, scale float64, metrics scrape, seen []string) ([]percentile, error) {
	switch e := e.(type) {
	case *parser.ParenExpr:
		return s.percentiles(e.Expr, scale, metrics, seen)
	case *parser.SubqueryExpr:
		return s.percentiles(e.Expr, scale, metrics, seen)
	case *parser.MatrixSelector:
		return s.percentiles(e.VectorSelector, scale, metrics, seen)
	case *parser.VectorSelector:
		name := metricName(e)
		if slices.Contains(seen, name) {
			return nil, nil
		}
		if why := s.missing(e, metrics, nil); why != "" {
			return nil, errors.New(why)
		}
		var all []percentile
		for _, r := range s.recorded(e) {
			found, err := s.percentiles(r.expr, scale, metrics, append(slices.Clone(seen), name))
			if err != nil {
				return nil, err
			}
			all = append(all, found...)
		}
		return all, nil
	case *parser.AggregateExpr:
		// These return one of the values they are given, so each value can be judged by itself.
		if slices.Contains([]parser.ItemType{parser.MAX, parser.MIN, parser.TOPK, parser.BOTTOMK}, e.Op) {
			return s.percentiles(e.Expr, scale, metrics, seen)
		}
	case *parser.Call:
		switch e.Func.Name {
		case "histogram_quantile":
			return []percentile{{e, scale}}, nil
		case "max_over_time", "min_over_time", "last_over_time", "label_replace", "label_join", "sort", "sort_desc":
			return s.percentiles(e.Args[0], scale, metrics, seen)
		}
	case *parser.BinaryExpr:
		left, leftFixed := constant(e.LHS)
		right, rightFixed := constant(e.RHS)
		switch {
		case e.Op == parser.MUL && rightFixed && right > 0:
			return s.percentiles(e.LHS, scale*right, metrics, seen)
		case e.Op == parser.MUL && leftFixed && left > 0:
			return s.percentiles(e.RHS, scale*left, metrics, seen)
		case e.Op == parser.DIV && rightFixed && right > 0:
			return s.percentiles(e.LHS, scale/right, metrics, seen)
		case e.Op == parser.LAND || e.Op == parser.LUNLESS:
			return s.percentiles(e.LHS, scale, metrics, seen)
		}
	}
	if s.hasPercentile(e, seen) {
		return nil, errors.New("The percentile goes through a calculation that bucketbound does not follow.")
	}
	if why := s.missing(e, metrics, nil); why != "" {
		return nil, errors.New(why)
	}
	return nil, nil
}

func (s *ruleSet) hasPercentile(e parser.Expr, seen []string) bool {
	has := false
	parser.Inspect(e, func(n parser.Node, _ []parser.Node) error {
		switch n := n.(type) {
		case *parser.Call:
			has = has || n.Func.Name == "histogram_quantile" || n.Func.Name == "histogram_quantiles"
		case *parser.VectorSelector:
			if name := metricName(n); !slices.Contains(seen, name) {
				for _, r := range s.recorded(n) {
					has = has || s.hasPercentile(r.expr, append(slices.Clone(seen), name))
				}
			}
		}
		return nil
	})
	return has
}

// constant works out numbers such as 300 / 1000.
func constant(e parser.Expr) (float64, bool) {
	switch e := e.(type) {
	case *parser.NumberLiteral:
		return e.Val, true
	case *parser.ParenExpr:
		return constant(e.Expr)
	case *parser.UnaryExpr:
		v, ok := constant(e.Expr)
		if e.Op == parser.SUB {
			v = -v
		}
		return v, ok
	case *parser.BinaryExpr:
		a, aFixed := constant(e.LHS)
		b, bFixed := constant(e.RHS)
		if aFixed && bFixed {
			switch e.Op {
			case parser.ADD:
				return a + b, true
			case parser.SUB:
				return a - b, true
			case parser.MUL:
				return a * b, true
			case parser.DIV:
				return a / b, true
			}
		}
	}
	return 0, false
}

// use is one check on one bucket list.
type use struct {
	metric string
	layout layout
	check  check
}

type alert struct {
	where, name, title, reason string
	verdict                    verdict
	partlyDead                 bool // a guess, but never or always true for at least one bucket list
	partlyUnchecked            bool // a guess, but at least one bucket list was not checked
	part                       bool // it is only a part of the alert, so the alert can still fire
	uses                       []use
	ignored                    []string // labels in the rule that were not used
}

// result is the verdict in words.
func (a alert) result() string {
	switch {
	case a.part && a.verdict == never:
		return "NEVER TRUE"
	case a.part && a.verdict == always:
		return "ALWAYS TRUE"
	}
	return a.verdict.String()
}

// percentileAlerts judges every comparison with a percentile in the rules.
func (s *ruleSet) percentileAlerts(metrics scrape) []alert {
	var alerts []alert
	for _, r := range s.rules {
		whole := r.expr
		for p, ok := whole.(*parser.ParenExpr); ok; p, ok = whole.(*parser.ParenExpr) {
			whole = p.Expr
		}
		parser.Inspect(r.expr, func(n parser.Node, _ []parser.Node) error {
			b, ok := n.(*parser.BinaryExpr)
			if !ok || !b.Op.IsComparisonOperator() {
				return nil
			}
			var found []alert
			if s.hasPercentile(b.LHS, nil) || s.hasPercentile(b.RHS, nil) {
				found = s.compare(b, metrics)
			} else if why := s.missing(b, metrics, nil); why != "" {
				found = []alert{{verdict: unknown, reason: why}}
			}
			for i := range found {
				found[i].where, found[i].name = r.where, r.name
				found[i].part = parser.Expr(b) != whole || b.ReturnBool || r.record || len(found) > 1
			}
			alerts = append(alerts, found...)
			return nil
		})
	}
	return alerts
}

func (s *ruleSet) compare(b *parser.BinaryExpr, metrics scrape) []alert {
	unchecked := func(why string) alert { return alert{verdict: unknown, reason: why} }
	op, side := b.Op, b.LHS
	threshold, fixed := constant(b.RHS)
	if !fixed {
		threshold, fixed = constant(b.LHS)
		side = b.RHS
		op = map[parser.ItemType]parser.ItemType{
			parser.GTR: parser.LSS, parser.GTE: parser.LTE, parser.LSS: parser.GTR, parser.LTE: parser.GTE,
		}[b.Op]
	}
	if !fixed || math.IsNaN(threshold) {
		return []alert{unchecked("The percentile is not compared with a fixed number.")}
	}
	if !slices.Contains([]parser.ItemType{parser.GTR, parser.GTE, parser.LSS, parser.LTE}, op) {
		return []alert{unchecked("Only >, >=, < and <= are checked.")}
	}
	found, err := s.percentiles(side, 1, metrics, nil)
	if err != nil {
		return []alert{unchecked(err.Error())}
	}
	var alerts []alert
	for _, p := range found {
		q, fixed := constant(p.call.Args[0])
		if !fixed || !(q > 0 && q <= 1) {
			alerts = append(alerts, unchecked("The first argument of histogram_quantile is not a number above 0 and up to 1."))
			continue
		}
		sources, err := s.buckets(p.call.Args[1], metrics, nil)
		if err != nil {
			alerts = append(alerts, unchecked(err.Error()))
			continue
		}
		c := check{op, threshold / p.scale}
		for _, from := range sources {
			metric := metricName(from.selector)
			a := judgeSeries(from, c, metrics)
			a.title = fmt.Sprintf("p%s of %s %s %s", num(q*100), clean(strings.TrimSuffix(metric, "_bucket")), op, num(c.threshold))
			a.ignored = append(a.ignored, s.recordedLabels(side)...)
			a.ignored = append(a.ignored, s.recordedLabels(p.call.Args[1])...)
			alerts = append(alerts, a)
		}
	}
	return alerts
}

// recordedLabels returns the labels that e selects on recorded metrics and that the recording rules do
// not set. Where they come from is not followed.
func (s *ruleSet) recordedLabels(e parser.Expr) []string {
	var names []string
	parser.Inspect(e, func(n parser.Node, _ []parser.Node) error {
		if v, ok := n.(*parser.VectorSelector); ok {
			for _, r := range s.recorded(v) {
				for _, m := range v.LabelMatchers {
					if _, set := r.labels[m.Name]; !set && m.Name != labels.MetricName {
						names = append(names, m.Name)
					}
				}
			}
		}
		return nil
	})
	return names
}

// judgeSeries gives the worst verdict among the bucket lists that a selector matches.
func judgeSeries(from source, c check, metrics scrape) alert {
	if from.lost {
		return alert{verdict: never, reason: "An aggregation drops the le label, so Prometheus finds no percentile. Add le to it."}
	}
	layouts, ignored := metrics.layouts(from.selector)
	if len(layouts) == 0 {
		return alert{verdict: unknown, reason: "No series of this metric in the metrics files matches the labels in the rule."}
	}
	a := alert{ignored: ignored}
	agree := true
	var notChecked string
	for i, l := range layouts {
		a.uses = append(a.uses, use{metricName(from.selector), l, c})
		verdict, reason := judge(l, c)
		agree = agree && (i == 0 || verdict == a.verdict)
		if verdict == unknown {
			notChecked = reason
		}
		if verdict > a.verdict {
			a.verdict, a.reason = verdict, reason
		}
	}
	if !agree {
		if a.verdict > guess {
			a.verdict = guess // another list can still fire, or stay silent
			a.partlyDead = true
		}
		a.reason += fmt.Sprintf("\nThe matching series have %d different bucket lists. This is the worst.", len(layouts))
		if a.verdict == guess && notChecked != "" {
			a.partlyUnchecked = true
			a.reason += "\nAnother list was not checked. " + notChecked
		}
	}
	if a.verdict == decided && !sameBound(layouts, c.threshold) {
		a.verdict = guess
		a.reason = "Not all series write the bound " + num(c.threshold) + " with the same digits, such as 0.15 and\n" +
			"0.15000000000000002. Prometheus takes these for different buckets."
	}
	return a
}

// sameBound says whether the bound next to t is the same number in every list.
func sameBound(layouts []layout, t float64) bool {
	var bounds []float64
	for _, l := range layouts {
		for _, bound := range l {
			if same(bound, t) {
				bounds = append(bounds, bound)
			}
		}
	}
	return len(slices.Compact(bounds)) <= 1
}

// leMatchers collects the le="..." selectors of every rule, by metric: those bounds must stay.
func (s *ruleSet) leMatchers() map[string][]*labels.Matcher {
	pins := map[string][]*labels.Matcher{}
	for _, r := range s.rules {
		parser.Inspect(r.expr, func(n parser.Node, _ []parser.Node) error {
			if v, ok := n.(*parser.VectorSelector); ok {
				for _, m := range v.LabelMatchers {
					if m.Name == labels.BucketLabel && (m.Type == labels.MatchEqual || m.Type == labels.MatchRegexp) {
						pins[metricName(v)] = append(pins[metricName(v)], m)
					}
				}
			}
			return nil
		})
	}
	return pins
}
