package main

import (
	"testing"

	"github.com/kakwa/strangsible/config"
)

// TestLocalServerURL checks the URL the worker's embedded lookup plugins use to
// reach this server's REST API, derived from the configured listen address.
func TestLocalServerURL(t *testing.T) {
	tests := []struct {
		name string
		srv  cfg.ServerConfig
		want string
	}{
		{
			name: "default wildcard listen",
			srv:  cfg.ServerConfig{ListenAddr: ":8080"},
			want: "http://127.0.0.1:8080",
		},
		{
			name: "explicit ipv4 wildcard",
			srv:  cfg.ServerConfig{ListenAddr: "0.0.0.0:9090"},
			want: "http://127.0.0.1:9090",
		},
		{
			name: "ipv6 wildcard",
			srv:  cfg.ServerConfig{ListenAddr: "[::]:8080"},
			want: "http://127.0.0.1:8080",
		},
		{
			name: "ipv6 loopback literal keeps brackets",
			srv:  cfg.ServerConfig{ListenAddr: "[::1]:8080"},
			want: "http://[::1]:8080",
		},
		{
			name: "explicit loopback",
			srv:  cfg.ServerConfig{ListenAddr: "127.0.0.1:8080"},
			want: "http://127.0.0.1:8080",
		},
		{
			name: "named host",
			srv:  cfg.ServerConfig{ListenAddr: "strangsible.internal:8443"},
			want: "http://strangsible.internal:8443",
		},
		{
			name: "tls switches scheme to https",
			srv: cfg.ServerConfig{
				ListenAddr: ":8443",
				TLS:        cfg.TLSConfig{Enabled: true},
			},
			want: "https://127.0.0.1:8443",
		},
		{
			name: "unparseable listen addr yields empty",
			srv:  cfg.ServerConfig{ListenAddr: "not-a-port"},
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := localServerURL(tt.srv); got != tt.want {
				t.Errorf("localServerURL(%q) = %q, want %q", tt.srv.ListenAddr, got, tt.want)
			}
		})
	}
}
