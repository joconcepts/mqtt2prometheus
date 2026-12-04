// Command mqtt2prometheus subscribes to MQTT topics and exposes their values
// as Prometheus gauges, driven by a YAML config.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"gopkg.in/yaml.v3"

	"github.com/joconcepts/mqtt2prometheus/internal/broker"
	"github.com/joconcepts/mqtt2prometheus/internal/metrics"
)

type config struct {
	MQTT    broker.Config    `yaml:"mqtt"`
	Metrics []metrics.Config `yaml:"metrics"`
}

func main() {
	listen := flag.String("listen", ":8000", "address to serve /metrics on")
	debug := flag.Bool("debug", false, "log messages that yield no value")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: %s [flags] config.yml\n", os.Args[0])
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	if *debug {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}
	if err := run(flag.Arg(0), *listen); err != nil {
		slog.Error("exiting", "err", err)
		os.Exit(1)
	}
}

func run(configPath, listen string) error {
	cfg, err := loadConfig(configPath)
	if err != nil {
		return err
	}
	ms, err := metrics.Compile(cfg.Metrics, prometheus.DefaultRegisterer)
	if err != nil {
		return err
	}
	opts, err := broker.Options(cfg.MQTT)
	if err != nil {
		return err
	}

	onMessage := func(_ mqtt.Client, msg mqtt.Message) {
		metrics.Handle(ms, msg.Topic(), msg.Payload())
	}

	// Fatal errors from the subscribe handler and the HTTP server. Without its
	// subscriptions the exporter would serve stale values, so it exits instead
	// and lets the supervisor restart it.
	errc := make(chan error, 1)
	opts.
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			slog.Warn("mqtt connection lost", "err", err)
		}).
		SetOnConnectHandler(func(c mqtt.Client) {
			slog.Info("mqtt connected", "broker", opts.Servers[0].String())
			if err := broker.Subscribe(c, cfg.MQTT.Topics, onMessage); err != nil {
				select {
				case errc <- fmt.Errorf("mqtt subscribe: %w", err):
				default:
				}
			}
		})

	// Fail fast on the first connect so bad credentials show up as an exit error
	// (paho only logs failed retries at debug level). Reconnects stay automatic.
	if t := mqtt.NewClient(opts).Connect(); t.Wait() && t.Error() != nil {
		return fmt.Errorf("mqtt connect: %w", t.Error())
	}

	metrics.StartSweeps(ms)

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	srv := &http.Server{
		Addr:              listen,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	slog.Info("serving metrics", "addr", listen)
	go func() { errc <- srv.ListenAndServe() }()

	return <-errc
}

func loadConfig(path string) (*config, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the path is the operator's own CLI argument
	if err != nil {
		return nil, err
	}
	// KnownFields rejects typos and keys from the old Python schema, which
	// would otherwise be dropped silently.
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var cfg config
	// An empty file is io.EOF: let the checks below say what is missing.
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &cfg, nil
}
