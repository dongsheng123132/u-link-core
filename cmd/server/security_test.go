package main

import "testing"

func TestIsLoopbackHost(t *testing.T) {
	for _, host := range []string{"localhost", "LOCALHOST", "127.0.0.1", "::1", "[::1]"} {
		if !isLoopbackHost(host) {
			t.Errorf("isLoopbackHost(%q) = false, want true", host)
		}
	}
	for _, host := range []string{"0.0.0.0", "192.0.2.1", "relay.example.com", ""} {
		if isLoopbackHost(host) {
			t.Errorf("isLoopbackHost(%q) = true, want false", host)
		}
	}
}

func TestValidateRelaySecurity(t *testing.T) {
	const (
		shortAgent = "agent-test"
		shortCtl   = "controller-test"
		longAgent  = "0123456789abcdef0123456789abcdef"
		longCtl    = "fedcba9876543210fedcba9876543210"
	)
	tests := []struct {
		name, host, agent, ctl string
		keys                   bool
		cert, key              string
		wantErr                bool
	}{
		{"loopback development", "127.0.0.1", shortAgent, shortCtl, true, "", "", false},
		{"loopback legacy migration", "localhost", shortAgent, shortCtl, false, "", "", false},
		{"public secure", "0.0.0.0", longAgent, longCtl, true, "cert.pem", "key.pem", false},
		{"public without keys", "0.0.0.0", longAgent, longCtl, false, "cert.pem", "key.pem", true},
		{"public without TLS", "0.0.0.0", longAgent, longCtl, true, "", "", true},
		{"partial TLS config", "127.0.0.1", shortAgent, shortCtl, true, "cert.pem", "", true},
		{"empty agent token loopback", "127.0.0.1", "", shortCtl, true, "", "", true},
		{"empty controller token loopback", "127.0.0.1", shortAgent, "", true, "", "", true},
		{"placeholder agent token loopback", "127.0.0.1", "REPLACE_WITH_AGENT_TOKEN", shortCtl, true, "", "", true},
		{"placeholder controller token loopback", "127.0.0.1", shortAgent, "replace-with-a-long-random-controller-token", true, "", "", true},
		{"short agent token non-loopback", "0.0.0.0", shortAgent, longCtl, true, "cert.pem", "key.pem", true},
		{"short controller token non-loopback", "0.0.0.0", longAgent, shortCtl, true, "cert.pem", "key.pem", true},
		{"placeholder agent token non-loopback", "0.0.0.0", "replace-with-a-long-random-agent-token", longCtl, true, "cert.pem", "key.pem", true},
		{"identical tokens rejected", "127.0.0.1", longAgent, longAgent, true, "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateRelaySecurity(tt.host, tt.agent, tt.ctl, tt.keys, tt.cert, tt.key)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateRelaySecurity() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
