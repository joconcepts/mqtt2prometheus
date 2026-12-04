package main

import (
	"bytes"
	"errors"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"gopkg.in/yaml.v3"

	"github.com/joconcepts/mqtt2prometheus/internal/broker"
	"github.com/joconcepts/mqtt2prometheus/internal/metrics"
)

var update = flag.Bool("update", false, "rewrite example/metrics.txt")

// TestExample feeds example/messages.yml through example/config.yml and
// compares the exposed metrics with example/metrics.txt.
func TestExample(t *testing.T) {
	t.Parallel()

	cfg, err := loadConfig("example/config.yml")
	if err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	ms, err := metrics.Compile(cfg.Metrics, reg)
	if err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile("example/messages.yml")
	if err != nil {
		t.Fatal(err)
	}
	var msgs []struct{ Topic, Payload string }
	if err := yaml.Unmarshal(raw, &msgs); err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		metrics.Handle(ms, m.Topic, []byte(m.Payload))
	}

	const golden = "example/metrics.txt"
	if *update {
		if err := prometheus.WriteToTextfile(golden, reg); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if err := testutil.GatherAndCompare(reg, bytes.NewReader(want)); err != nil {
		t.Error(err, "\n(run go test -update if the change is intended)")
	}
}

// TestLocalConfig checks that the private config.yml compiles, when present.
func TestLocalConfig(t *testing.T) {
	t.Parallel()

	cfg, err := loadConfig("config.yml")
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("no config.yml")
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := metrics.Compile(cfg.Metrics, prometheus.NewRegistry()); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Options(cfg.MQTT); err != nil {
		t.Fatal(err)
	}
}

// TestConfigErrors checks that config mistakes stop the exporter at startup.
func TestConfigErrors(t *testing.T) {
	t.Parallel()

	const topics = "mqtt: {topics: [x]}\n"
	const okMetric = "metrics: [{name: m, labels: [], topics: [{topic: x}]}]\n"
	tests := []struct{ name, yaml, want string }{
		{"unknown key", topics + `
metrics:
  - name: m
    labels: [plug]
    topics: [{regex: '^t/(?P<plug>\w+)$', blacklist: {values: [Garage]}}]
`, "field blacklist not found"},
		{"exclude typo", topics + `
metrics:
  - name: m
    labels: [plug]
    topics: [{regex: '^t/(?P<plug>\w+)$', exclude: {plgu: [Garage]}}]
`, "exclude: plgu is not a label"},
		{"chained label_map", topics + `
metrics:
  - name: m
    labels: [device, room, floor]
    label_map:
      room: {from: device, values: {d1: kitchen}}
      floor: {from: room, values: {kitchen: ground}}
    topics: [{regex: '^t/(?P<device>\w+)$'}]
`, "from room is itself mapped"},
		{"default without jq", topics + `
metrics: [{name: m, labels: [], topics: [{topic: x, default: 0}]}]
`, "default needs jq"},
		{"negative expire", topics + `
metrics: [{name: m, labels: [], expire: -5m, topics: [{topic: x}]}]
`, "expire must not be negative"},
		{"no topics", okMetric, "mqtt.topics is empty"},
		{"empty file", "# nothing yet\n", "mqtt.topics is empty"},
		{"no host", topics + okMetric, "mqtt.host is empty"},
		{"tls files without enabled", "mqtt: {host: b, topics: [x], tls: {ca_file: ca.pem}}\n" + okMetric, "enabled is false"},
		{"tls cert without key", "mqtt: {host: b, topics: [x], tls: {enabled: true, cert_file: c.pem}}\n" + okMetric, "both cert_file and key_file"},
		{"tls ca not pem", "mqtt: {host: b, topics: [x], tls: {enabled: true, ca_file: $CONFIG}}\n" + okMetric, "no PEM certificates"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := loadAndCompile(t, tt.yaml)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

// loadAndCompile runs a config through every startup check. $CONFIG in it is
// replaced by the config file's own path.
func loadAndCompile(t *testing.T, yml string) error {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yml")
	yml = strings.ReplaceAll(yml, "$CONFIG", path)
	if err := os.WriteFile(path, []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		return err
	}
	if _, err := metrics.Compile(cfg.Metrics, prometheus.NewRegistry()); err != nil {
		return err
	}
	_, err = broker.Options(cfg.MQTT)
	return err
}
