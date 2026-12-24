package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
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

type ruleSet struct{ rules []rule }

// add reads a Prometheus rule file. In a Kubernetes PrometheusRule the groups are under spec.
func (s *ruleSet) add(file string, text []byte) error {
	type groups []struct {
		Rules []struct {
			Alert, Record string
			Expr          yaml.Node
			Labels        map[string]string
		}
	}
	promql := parser.NewParser(parser.Options{EnableExperimentalFunctions: true, EnableBinopFillModifiers: true})
	count := 0
	for documents := yaml.NewDecoder(bytes.NewReader(text)); ; {
		var document struct {
			Groups groups
			Spec   struct{ Groups groups }
		}
		if err := documents.Decode(&document); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		for _, group := range append(document.Groups, document.Spec.Groups...) {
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
				count++
			}
		}
	}
	if count == 0 {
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

// selectors lists the series an expression reads, following recording rules.
func (s *ruleSet) selectors(e parser.Expr, stop func(*parser.VectorSelector) bool, seen []string) []*parser.VectorSelector {
	var found []*parser.VectorSelector
	parser.Inspect(e, func(n parser.Node, _ []parser.Node) error {
		if v, ok := n.(*parser.VectorSelector); ok {
			records := s.recorded(v)
			if stop(v) || len(records) == 0 {
				found = append(found, v)
			} else if name := metricName(v); !slices.Contains(seen, name) {
				for _, r := range records {
					found = append(found, s.selectors(r.expr, stop, append(slices.Clone(seen), name))...)
				}
			}
		}
		return nil
	})
	return found
}

// percentile is one histogram_quantile call whose result is multiplied by scale.
type percentile struct {
	call  *parser.Call
	scale float64
}

// percentiles finds the histogram_quantile calls that e takes its values from. The error says why
// e cannot be followed. No calls and no error means that e has nothing to do with percentiles.
func (s *ruleSet) percentiles(e parser.Expr, scale float64, seen []string) ([]percentile, error) {
	switch e := e.(type) {
	case *parser.ParenExpr:
		return s.percentiles(e.Expr, scale, seen)
	case *parser.SubqueryExpr:
		return s.percentiles(e.Expr, scale, seen)
	case *parser.MatrixSelector:
		return s.percentiles(e.VectorSelector, scale, seen)
	case *parser.VectorSelector:
		name := metricName(e)
		if slices.Contains(seen, name) {
			return nil, nil
		}
		var all []percentile
		for _, r := range s.recorded(e) {
			found, err := s.percentiles(r.expr, scale, append(slices.Clone(seen), name))
			if err != nil {
				return nil, err
			}
			all = append(all, found...)
		}
		return all, nil
	case *parser.AggregateExpr:
		// These return one of the values they are given, so each value can be judged by itself.
		if slices.Contains([]parser.ItemType{parser.MAX, parser.MIN, parser.TOPK, parser.BOTTOMK}, e.Op) {
			return s.percentiles(e.Expr, scale, seen)
		}
	case *parser.Call:
		switch e.Func.Name {
		case "histogram_quantile":
			return []percentile{{e, scale}}, nil
		case "max_over_time", "min_over_time", "last_over_time", "label_replace", "label_join", "sort", "sort_desc":
			return s.percentiles(e.Args[0], scale, seen)
		}
	case *parser.BinaryExpr:
		left, leftFixed := constant(e.LHS)
		right, rightFixed := constant(e.RHS)
		switch {
		case e.Op == parser.MUL && rightFixed && right > 0:
			return s.percentiles(e.LHS, scale*right, seen)
		case e.Op == parser.MUL && leftFixed && left > 0:
			return s.percentiles(e.RHS, scale*left, seen)
		case e.Op == parser.DIV && rightFixed && right > 0:
			return s.percentiles(e.LHS, scale/right, seen)
		case e.Op == parser.LAND || e.Op == parser.LUNLESS:
			return s.percentiles(e.LHS, scale, seen)
		}
	}
	if s.hasPercentile(e, seen) {
		return nil, errors.New("The percentile goes through a calculation that bucketbound does not follow.")
	}
	return nil, nil
}

func (s *ruleSet) hasPercentile(e parser.Expr, seen []string) bool {
	has := false
	parser.Inspect(e, func(n parser.Node, _ []parser.Node) error {
		switch n := n.(type) {
		case *parser.Call:
			has = has || n.Func.Name == "histogram_quantile"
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

// dropsLe says whether an aggregation on the way from the buckets to e removes the le label.
func (s *ruleSet) dropsLe(e parser.Expr, seen []string) bool {
	switch e := e.(type) {
	case *parser.ParenExpr:
		return s.dropsLe(e.Expr, seen)
	case *parser.SubqueryExpr:
		return s.dropsLe(e.Expr, seen)
	case *parser.MatrixSelector:
		return s.dropsLe(e.VectorSelector, seen)
	case *parser.VectorSelector:
		name := metricName(e)
		return !slices.Contains(seen, name) && slices.ContainsFunc(s.recorded(e), func(r rule) bool {
			return s.dropsLe(r.expr, append(slices.Clone(seen), name))
		})
	case *parser.Call:
		return len(e.Args) > 0 && s.dropsLe(e.Args[0], seen)
	case *parser.AggregateExpr:
		if slices.Contains([]parser.ItemType{parser.SUM, parser.AVG, parser.MAX, parser.MIN}, e.Op) &&
			slices.Contains(e.Grouping, labels.BucketLabel) == e.Without {
			return true
		}
		return s.dropsLe(e.Expr, seen)
	}
	return false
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
	uses                       []use
	ignored                    []string // labels in the rule that the metrics file does not have
}

// percentileAlerts judges every comparison with a percentile in the rules.
func (s *ruleSet) percentileAlerts(metrics scrape) []alert {
	var alerts []alert
	for _, r := range s.rules {
		parser.Inspect(r.expr, func(n parser.Node, _ []parser.Node) error {
			if b, ok := n.(*parser.BinaryExpr); ok && b.Op.IsComparisonOperator() {
				if s.hasPercentile(b.LHS, nil) || s.hasPercentile(b.RHS, nil) {
					alerts = append(alerts, s.compare(r, b, metrics)...)
				}
			}
			return nil
		})
	}
	return alerts
}

func (s *ruleSet) compare(r rule, b *parser.BinaryExpr, metrics scrape) []alert {
	unchecked := func(title, why string) alert {
		return alert{where: r.where, name: r.name, title: title, verdict: unknown, reason: why}
	}
	op, side := b.Op, b.LHS
	threshold, fixed := constant(b.RHS)
	if !fixed {
		threshold, fixed = constant(b.LHS)
		side = b.RHS
		op = map[parser.ItemType]parser.ItemType{
			parser.GTR: parser.LSS, parser.GTE: parser.LTE, parser.LSS: parser.GTR, parser.LTE: parser.GTE,
		}[b.Op]
	}
	if !fixed {
		return []alert{unchecked("", "The percentile is not compared with a fixed number.")}
	}
	if !slices.Contains([]parser.ItemType{parser.GTR, parser.GTE, parser.LSS, parser.LTE}, op) {
		return []alert{unchecked("", "Only >, >=, < and <= are checked.")}
	}
	found, err := s.percentiles(side, 1, nil)
	if err != nil {
		return []alert{unchecked("", err.Error())}
	}
	var alerts []alert
	for _, p := range found {
		q, fixed := constant(p.call.Args[0])
		if !fixed || q <= 0 || q > 1 {
			alerts = append(alerts, unchecked("", "The first argument of histogram_quantile is not a number above 0 and up to 1."))
			continue
		}
		if s.dropsLe(p.call.Args[1], nil) {
			alerts = append(alerts, alert{where: r.where, name: r.name, verdict: never,
				reason: "An aggregation drops the le label, so Prometheus finds no percentile. Add le to it."})
			continue
		}
		c := check{op, threshold / p.scale}
		var metric string
		reads := s.selectors(p.call.Args[1], func(v *parser.VectorSelector) bool { return metrics[metricName(v)] != nil }, nil)
		before := len(alerts)
		for _, v := range reads {
			metric = metricName(v)
			if metrics[metric] == nil && !strings.HasSuffix(metric, "_bucket") {
				continue
			}
			title := fmt.Sprintf("p%s of %s %s %s", num(q*100), strings.TrimSuffix(metric, "_bucket"), op, num(c.threshold))
			alerts = append(alerts, judgeSeries(alert{where: r.where, name: r.name, title: title}, metric, v, c, metrics))
		}
		if len(alerts) == before {
			alerts = append(alerts, unchecked("", "It does not read a classic histogram, whose series end in _bucket."))
		}
	}
	return alerts
}

// judgeSeries fills in the worst verdict among the bucket lists that a selector matches.
func judgeSeries(a alert, metric string, v *parser.VectorSelector, c check, metrics scrape) alert {
	a.verdict = unknown
	if metrics[metric] == nil {
		a.reason = metric + " is not in the metrics file."
		return a
	}
	layouts, err := metrics.layouts(metric, v.LabelMatchers)
	if err != nil {
		a.reason = err.Error()
		return a
	}
	if len(layouts) == 0 {
		a.reason = "No series of this metric in the metrics file matches the labels in the rule."
		return a
	}
	for _, m := range v.LabelMatchers {
		if m.Name != labels.MetricName && !slices.ContainsFunc(metrics[metric], func(l labels.Labels) bool { return l.Has(m.Name) }) {
			a.ignored = append(a.ignored, m.Name)
		}
	}
	a.verdict = decided
	agree := true
	for i, l := range layouts {
		a.uses = append(a.uses, use{metric, l, c})
		verdict, reason := judge(l, c)
		agree = agree && (i == 0 || verdict == a.verdict)
		if verdict > a.verdict {
			a.verdict, a.reason = verdict, reason
		}
	}
	if !agree {
		// Another list can still fire, or stay silent, so never and always would claim too much.
		a.verdict = guess
		a.reason += fmt.Sprintf("\nThe matching series have %d different bucket lists. This is the worst.", len(layouts))
	}
	return a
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
