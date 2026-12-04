package metrics

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itchyny/gojq"
	"github.com/prometheus/client_golang/prometheus"
)

// Metric is a compiled Config: a registered gauge and the rules that feed it.
type Metric struct {
	gauge      *prometheus.GaugeVec
	labelNames []string
	labelMap   map[string]LabelMapping
	rules      []rule
	expire     time.Duration

	mu       sync.Mutex // makes set and sweep atomic, guards lastSeen
	lastSeen map[string]seenSeries
}

type seenSeries struct {
	labels prometheus.Labels
	at     time.Time
}

type rule struct {
	RuleConfig
	re *regexp.Regexp
	jq *gojq.Code
}

var (
	errNoValue = errors.New("no value")
	// Device firmware is not always strict about JSON.
	lenientJSON = json.JoinOptions(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
)

// Handle runs a message against every rule of every metric.
func Handle(metrics []*Metric, topic string, payload []byte) {
	for _, m := range metrics {
		for _, r := range m.rules {
			labels, ok := r.match(topic, m.labelMap)
			if !ok {
				continue
			}
			v, err := r.value(payload)
			switch {
			case errors.Is(err, errNoValue):
				slog.Debug("skipped", "topic", topic, "jq", r.JQ, "err", err)
			case err != nil:
				slog.Warn("bad value", "topic", topic, "jq", r.JQ, "err", err, "payload", string(payload))
			default:
				m.set(labels, v, time.Now())
			}
		}
	}
}

// StartSweeps deletes stale series in the background for metrics with an expire.
func StartSweeps(metrics []*Metric) {
	for _, m := range metrics {
		if m.expire > 0 {
			go func() {
				// Checking every expire/10 keeps a stale series around for at most 1.1x expire.
				for now := range time.Tick(m.expire / 10) {
					m.sweep(now)
				}
			}()
		}
	}
}

func (r *rule) match(topic string, labelMap map[string]LabelMapping) (prometheus.Labels, bool) {
	var groups []string
	if r.re == nil {
		if topic != r.Topic {
			return nil, false
		}
	} else if groups = r.re.FindStringSubmatch(topic); groups == nil {
		return nil, false
	}

	labels := prometheus.Labels{}
	maps.Copy(labels, r.Labels)
	if r.re != nil {
		for i, name := range r.re.SubexpNames() {
			if name != "" {
				labels[name] = groups[i]
			}
		}
	}
	for label, lm := range labelMap {
		if _, ok := labels[label]; ok {
			continue
		}
		mapped, ok := lm.Values[labels[lm.From]]
		if !ok {
			return nil, false // the series would miss a label
		}
		labels[label] = mapped
	}
	// After label_map, so mapped labels can be excluded too.
	for label, values := range r.Exclude {
		if slices.Contains(values, labels[label]) {
			return nil, false
		}
	}
	return labels, true
}

// value returns the raw payload as a number, or the first result of the jq
// expression. jq gets the parsed JSON, or the trimmed text as a string when the
// payload is not JSON (e.g. ON), so plain-text states can be mapped too.
// Broken JSON is an error rather than text, so it can't silently fall back to
// the default.
func (r *rule) value(payload []byte) (float64, error) {
	if r.jq == nil {
		return toFloat(strings.TrimSpace(string(payload)))
	}
	var doc any
	if err := json.Unmarshal(payload, &doc, lenientJSON); err != nil {
		text := strings.TrimSpace(string(payload))
		if strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
			return 0, fmt.Errorf("broken JSON: %w", err)
		}
		doc = text
	}
	out, _ := r.jq.Run(doc).Next() // no result comes back as nil, like null
	if err, isErr := out.(error); out == nil || isErr {
		switch {
		case r.Default != nil:
			return *r.Default, nil
		case isErr:
			return 0, fmt.Errorf("%w: %w", errNoValue, err)
		default:
			return 0, errNoValue
		}
	}
	return toFloat(out)
}

func toFloat(v any) (float64, error) {
	switch v := v.(type) {
	case float64:
		return v, nil
	case int:
		return float64(v), nil
	case *big.Int:
		f, _ := v.Float64()
		return f, nil
	case bool:
		if v {
			return 1, nil
		}
		return 0, nil
	case string:
		return strconv.ParseFloat(v, 64)
	default:
		return 0, fmt.Errorf("not a number: %v (%T)", v, v)
	}
}

func (m *Metric) set(labels prometheus.Labels, v float64, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gauge.With(labels).Set(v)
	if m.expire == 0 {
		return
	}
	key := make([]string, len(m.labelNames))
	for i, name := range m.labelNames {
		key[i] = labels[name]
	}
	m.lastSeen[strings.Join(key, "\xff")] = seenSeries{labels, now}
}

// sweep deletes series that have not been set within m.expire.
func (m *Metric) sweep(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.DeleteFunc(m.lastSeen, func(_ string, s seenSeries) bool {
		stale := now.Sub(s.at) > m.expire
		if stale {
			m.gauge.Delete(s.labels)
		}
		return stale
	})
}
