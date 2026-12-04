// Package metrics turns MQTT messages into Prometheus gauges, following the
// rules of the metrics section of the config.
package metrics

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/itchyny/gojq"
	"github.com/prometheus/client_golang/prometheus"
)

// Config is one entry of the metrics section of the config.
type Config struct {
	Name        string                  `yaml:"name"`
	Description string                  `yaml:"description"`
	Labels      []string                `yaml:"labels"`
	LabelMap    map[string]LabelMapping `yaml:"label_map"`
	Topics      []RuleConfig            `yaml:"topics"`
	Expire      time.Duration           `yaml:"expire"`
}

// LabelMapping derives a label by looking up the value of label From in Values.
type LabelMapping struct {
	From   string            `yaml:"from"`
	Values map[string]string `yaml:"values"`
}

// RuleConfig matches either an exact Topic or a Regex whose named groups
// become labels. Default replaces a missing, null or failed jq result.
type RuleConfig struct {
	Topic   string              `yaml:"topic"`
	Regex   string              `yaml:"regex"`
	Labels  map[string]string   `yaml:"labels"`
	Exclude map[string][]string `yaml:"exclude"`
	JQ      string              `yaml:"jq"`
	Default *float64            `yaml:"default"`
}

// Compile validates the configs and registers a gauge for each with reg.
func Compile(cfgs []Config, reg prometheus.Registerer) ([]*Metric, error) {
	metrics := make([]*Metric, 0, len(cfgs))
	for _, mc := range cfgs {
		if err := checkMetric(mc); err != nil {
			return nil, fmt.Errorf("metric %s: %w", mc.Name, err)
		}
		m := &Metric{
			gauge:      prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: mc.Name, Help: mc.Description}, mc.Labels),
			labelNames: mc.Labels,
			labelMap:   mc.LabelMap,
			expire:     mc.Expire,
			lastSeen:   map[string]seenSeries{},
		}
		if err := reg.Register(m.gauge); err != nil {
			return nil, fmt.Errorf("metric %s: %w", mc.Name, err)
		}
		for i, rc := range mc.Topics {
			r, err := compileRule(rc, mc)
			if err != nil {
				return nil, fmt.Errorf("metric %s, topic #%d: %w", mc.Name, i+1, err)
			}
			m.rules = append(m.rules, r)
		}
		metrics = append(metrics, m)
	}
	return metrics, nil
}

func checkMetric(mc Config) error {
	if mc.Expire < 0 {
		return errors.New("expire must not be negative")
	}
	for label, lm := range mc.LabelMap {
		// Map iteration order would decide whether lm.From is already set.
		if _, mapped := mc.LabelMap[lm.From]; mapped {
			return fmt.Errorf("label_map %s: from %s is itself mapped, chains are not supported", label, lm.From)
		}
	}
	return nil
}

// compileRule also checks that the rule yields exactly the metric's labels,
// so a typo fails at startup instead of panicking on the first message.
func compileRule(rc RuleConfig, mc Config) (rule, error) {
	r := rule{RuleConfig: rc}
	if (rc.Topic == "") == (rc.Regex == "") {
		return r, errors.New("set exactly one of topic or regex")
	}

	if rc.Regex != "" {
		re, err := regexp.Compile(rc.Regex)
		if err != nil {
			return r, err
		}
		r.re = re
	}
	if err := checkRuleLabels(rc, r.re, mc); err != nil {
		return r, err
	}
	if rc.Default != nil && rc.JQ == "" {
		return r, errors.New("default needs jq")
	}

	if rc.JQ != "" {
		q, err := gojq.Parse(rc.JQ)
		if err != nil {
			return r, fmt.Errorf("jq: %w", err)
		}
		if r.jq, err = gojq.Compile(q); err != nil {
			return r, fmt.Errorf("jq: %w", err)
		}
	}
	return r, nil
}

// checkRuleLabels compares the labels the rule yields with the metric's, and
// checks that exclude only refers to the metric's labels.
func checkRuleLabels(rc RuleConfig, re *regexp.Regexp, mc Config) error {
	have := slices.Collect(maps.Keys(rc.Labels))
	if re != nil {
		for _, name := range re.SubexpNames() {
			if name != "" {
				have = append(have, name)
			}
		}
	}
	for label, lm := range mc.LabelMap {
		if slices.Contains(have, lm.From) && !slices.Contains(have, label) {
			have = append(have, label)
		}
	}
	slices.Sort(have)
	if want := slices.Sorted(slices.Values(mc.Labels)); !slices.Equal(have, want) {
		return fmt.Errorf("rule yields labels %v, metric has %v", have, want)
	}
	for label := range rc.Exclude {
		if !slices.Contains(mc.Labels, label) {
			return fmt.Errorf("exclude: %s is not a label of the metric", label)
		}
	}
	return nil
}
