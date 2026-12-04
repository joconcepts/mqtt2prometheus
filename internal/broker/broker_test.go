package broker

import "testing"

func TestBrokerURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		cfg  Config
		want string
	}{
		{Config{Host: "b", Topics: []string{"x"}}, "tcp://b:1883"},
		{Config{Host: "b", Port: 1884, Topics: []string{"x"}}, "tcp://b:1884"},
		{Config{Host: "b", Topics: []string{"x"}, TLS: TLSConfig{Enabled: true}}, "ssl://b:8883"},
	}
	for _, tt := range tests {
		opts, err := Options(tt.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got := opts.Servers[0].String(); got != tt.want {
			t.Errorf("broker = %s, want %s", got, tt.want)
		}
	}
}
