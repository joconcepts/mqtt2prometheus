// Package broker builds the MQTT connection settings and subscribes to topics.
package broker

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"uuid"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

// Config is the mqtt section of the config.
type Config struct {
	Host     string    `yaml:"host"`
	Port     int       `yaml:"port"` // 0 means 1883, or 8883 with TLS
	User     string    `yaml:"user"`
	Password string    `yaml:"password"`
	Topics   []string  `yaml:"topics"`
	TLS      TLSConfig `yaml:"tls"`
}

// TLSConfig verifies the broker against CAFile, or the system roots when it is
// empty. CertFile and KeyFile add a client certificate.
type TLSConfig struct {
	Enabled  bool   `yaml:"enabled"`
	CAFile   string `yaml:"ca_file"`
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
}

// Options builds the broker connection settings. Handlers are added by the caller.
func Options(c Config) (*mqtt.ClientOptions, error) {
	if len(c.Topics) == 0 {
		return nil, errors.New("mqtt.topics is empty, nothing to subscribe to")
	}
	if c.Host == "" {
		return nil, errors.New("mqtt.host is empty")
	}
	opts := mqtt.NewClientOptions()
	scheme, port := "tcp", 1883
	switch {
	case c.TLS.Enabled:
		tc, err := c.TLS.build()
		if err != nil {
			return nil, fmt.Errorf("mqtt.tls: %w", err)
		}
		opts.SetTLSConfig(tc)
		scheme, port = "ssl", 8883
	case c.TLS != TLSConfig{}:
		return nil, errors.New("mqtt.tls: files are set but enabled is false")
	}
	if c.Port != 0 {
		port = c.Port
	}
	return opts.
		AddBroker(scheme + "://" + net.JoinHostPort(c.Host, strconv.Itoa(port))).
		SetClientID("mqtt2prom-" + uuid.New().String()).
		SetUsername(c.User).
		SetPassword(c.Password), nil
}

func (t TLSConfig) build() (*tls.Config, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if t.CAFile != "" {
		pem, err := os.ReadFile(t.CAFile)
		if err != nil {
			return nil, err
		}
		tc.RootCAs = x509.NewCertPool()
		if !tc.RootCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s: no PEM certificates found", t.CAFile)
		}
	}
	if (t.CertFile == "") != (t.KeyFile == "") {
		return nil, errors.New("set both cert_file and key_file, or neither")
	}
	if t.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile)
		if err != nil {
			return nil, err
		}
		tc.Certificates = []tls.Certificate{cert}
	}
	return tc, nil
}

// Subscribe also checks the per-topic return codes: paho reports a filter the
// broker refused (e.g. denied by an ACL) only there, not as an error.
func Subscribe(c mqtt.Client, topics []string, cb mqtt.MessageHandler) error {
	filters := make(map[string]byte, len(topics))
	for _, t := range topics {
		filters[t] = 0
	}
	t := c.SubscribeMultiple(filters, cb)
	if t.Wait(); t.Error() != nil {
		if !c.IsConnectionOpen() {
			// Lost the connection mid-subscribe: paho reconnects and OnConnect
			// subscribes again, so this is not fatal.
			slog.Warn("mqtt subscribe interrupted", "err", t.Error())
			return nil
		}
		return t.Error()
	}
	st, ok := t.(*mqtt.SubscribeToken)
	if !ok {
		return nil
	}
	for topic, code := range st.Result() {
		if code == 0x80 {
			return fmt.Errorf("broker refused %q", topic)
		}
	}
	return nil
}
