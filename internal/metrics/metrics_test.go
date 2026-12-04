package metrics

import (
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"gopkg.in/yaml.v3"
)

func TestExpire(t *testing.T) {
	t.Parallel()

	var cfgs []Config
	err := yaml.Unmarshal([]byte(`
- name: t
  labels: [sensor]
  expire: 30m
  topics:
    - regex: '^s/(?P<sensor>\w+)$'
`), &cfgs)
	if err != nil {
		t.Fatal(err)
	}
	metrics, err := Compile(cfgs, prometheus.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	m := metrics[0]
	if m.expire != 30*time.Minute {
		t.Fatalf("expire = %v, want 30m", m.expire)
	}

	t0 := time.Now()
	m.set(prometheus.Labels{"sensor": "a"}, 1, t0)
	m.set(prometheus.Labels{"sensor": "b"}, 2, t0.Add(20*time.Minute))

	m.sweep(t0.Add(29 * time.Minute))
	if n := testutil.CollectAndCount(m.gauge); n != 2 {
		t.Fatalf("after 29m: %d series, want 2", n)
	}
	m.sweep(t0.Add(31 * time.Minute)) // a is stale, b is not
	if n := testutil.CollectAndCount(m.gauge); n != 1 {
		t.Fatalf("after 31m: %d series, want 1", n)
	}
	if got := testutil.ToFloat64(m.gauge.With(prometheus.Labels{"sensor": "b"})); got != 2 {
		t.Errorf("b = %v, want 2", got)
	}
	m.set(prometheus.Labels{"sensor": "a"}, 3, t0.Add(32*time.Minute)) // a comes back
	if n := testutil.CollectAndCount(m.gauge); n != 2 {
		t.Errorf("after re-set: %d series, want 2", n)
	}
}

func TestExcludeMappedLabel(t *testing.T) {
	t.Parallel()

	r, err := compileRule(RuleConfig{
		Regex:   `^t/(?P<device>\w+)$`,
		Exclude: map[string][]string{"room": {"garage"}},
	}, Config{
		Labels:   []string{"device", "room"},
		LabelMap: map[string]LabelMapping{"room": {From: "device", Values: map[string]string{"d1": "garage", "d2": "kitchen"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]LabelMapping{"room": {From: "device", Values: map[string]string{"d1": "garage", "d2": "kitchen"}}}
	if _, ok := r.match("t/d1", m); ok {
		t.Error("t/d1 maps to room=garage and should be excluded")
	}
	if _, ok := r.match("t/d2", m); !ok {
		t.Error("t/d2 should match")
	}
}

func TestBrokenJSON(t *testing.T) {
	t.Parallel()

	r, err := compileRule(RuleConfig{Topic: "x", JQ: ".v", Default: new(0.0)}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.value([]byte(`{"v": 5`)); err == nil || errors.Is(err, errNoValue) {
		t.Errorf("truncated JSON: err = %v, want a bad-value error", err)
	}
	if v, err := r.value([]byte(`ON`)); err != nil || v != 0 {
		t.Errorf("plain text: %v, %v, want default 0", v, err)
	}
}
