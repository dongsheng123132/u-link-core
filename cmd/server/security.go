package main

import (
	"fmt"
	"net"
	"strings"
)

func isLoopbackHost(host string) bool {
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isPlaceholderToken(token string) bool {
	t := strings.ToLower(strings.TrimSpace(token))
	if t == "" {
		return false
	}
	switch t {
	case "replace_with_agent_token", "replace_with_controller_token",
		"replace-with-a-long-random-agent-token", "replace-with-a-long-random-controller-token",
		"changeme", "change-me", "change_me", "your-token-here":
		return true
	}
	return strings.Contains(t, "replace_with_") || strings.Contains(t, "replace-with-a-long-random")
}

func validateToken(name, token string, requireLong bool) error {
	t := strings.TrimSpace(token)
	if t == "" {
		return fmt.Errorf("%s is required; set it in the environment or flag", name)
	}
	if isPlaceholderToken(t) {
		return fmt.Errorf("%s is still a placeholder value; generate a long random token", name)
	}
	if requireLong && len(t) < 16 {
		return fmt.Errorf("%s must be at least 16 characters on a non-loopback listener", name)
	}
	return nil
}

// validateRelaySecurity is the startup gate for the relay. Tokens are checked
// for every listener (empty/placeholders never start); non-loopback listeners
// additionally require strong tokens, device-key enforcement, and TLS.
func validateRelaySecurity(listenHost, agentToken, controllerToken string, requireDeviceKeys bool, tlsCert, tlsKey string) error {
	if (tlsCert == "") != (tlsKey == "") {
		return fmt.Errorf("TLS certificate and key must be configured together")
	}
	loopback := isLoopbackHost(listenHost)
	if err := validateToken("AGENT_TOKEN", agentToken, !loopback); err != nil {
		return err
	}
	if err := validateToken("CONTROLLER_TOKEN", controllerToken, !loopback); err != nil {
		return err
	}
	if strings.TrimSpace(agentToken) == strings.TrimSpace(controllerToken) {
		return fmt.Errorf("AGENT_TOKEN and CONTROLLER_TOKEN must be different values")
	}
	if loopback {
		return nil
	}
	if !requireDeviceKeys {
		return fmt.Errorf("refusing non-loopback listen on %q with device key enforcement disabled; enable REQUIRE_DEVICE_KEYS or --require-device-keys", listenHost)
	}
	if tlsCert == "" {
		return fmt.Errorf("refusing non-loopback listen on %q without TLS; configure TLS_CERT and TLS_KEY", listenHost)
	}
	return nil
}
