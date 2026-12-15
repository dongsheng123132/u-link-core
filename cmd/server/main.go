package main

import (
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"

	"github.com/dongsheng123132/remote-agent/internal/server"
)

func main() {
	port := flag.Int("port", 8900, "server listen port")
	listenHost := flag.String("listen", "127.0.0.1", "listen host (non-loopback requires TLS and device keys)")
	agentToken := flag.String("agent-token", "", "token for agent connections (public)")
	controllerToken := flag.String("controller-token", "", "token for controller connections (secret)")
	tlsCert := flag.String("tls-cert", "", "TLS certificate file path")
	tlsKey := flag.String("tls-key", "", "TLS private key file path")
	requireKeys := flag.Bool("require-device-keys", true, "require Ed25519 device keys + pairing codes")
	stateFile := flag.String("state-file", "", "persist device keys to this JSON file (env: STATE_FILE); empty = memory-only")
	flag.Parse()

	// Prefer environment variables over flags (avoids token in process list)
	if env := os.Getenv("AGENT_TOKEN"); env != "" {
		*agentToken = env
	}
	if env := os.Getenv("CONTROLLER_TOKEN"); env != "" {
		*controllerToken = env
	}
	if env := os.Getenv("TLS_CERT"); env != "" {
		*tlsCert = env
	}
	if env := os.Getenv("TLS_KEY"); env != "" {
		*tlsKey = env
	}
	if env := os.Getenv("STATE_FILE"); env != "" {
		*stateFile = env
	}
	if env := os.Getenv("REQUIRE_DEVICE_KEYS"); env != "" {
		v, err := strconv.ParseBool(env)
		if err != nil {
			log.Fatalf("REQUIRE_DEVICE_KEYS must be true/false: %v", err)
		}
		*requireKeys = v
	}

	if err := validateRelaySecurity(*listenHost, *agentToken, *controllerToken, *requireKeys, *tlsCert, *tlsKey); err != nil {
		log.Fatal(err)
	}

	hub := server.NewHub(*agentToken, *controllerToken)
	hub.SetRequireDeviceKeys(*requireKeys)
	if *stateFile != "" {
		store, err := server.NewKeyStore(*stateFile)
		if err != nil {
			log.Fatalf("state file: %v", err)
		}
		if err := hub.AttachStore(store); err != nil {
			log.Fatalf("load state file: %v", err)
		}
		log.Printf("Device key state: %s (durable; bindings survive restart)", *stateFile)
	} else if !isLoopbackHost(*listenHost) {
		log.Printf("WARNING: STATE_FILE is not set; device bindings are memory-only and will be lost on restart")
	}
	if *requireKeys {
		log.Printf("Device identity enforcement: ON (Ed25519 key + one-time pairing code required)")
	} else {
		log.Printf("WARNING: legacy device authentication is enabled on loopback only")
	}
	handler := server.NewHandler(hub)

	http.HandleFunc("/ws/agent", handler.HandleAgent)
	http.HandleFunc("/ws/controller", handler.HandleController)

	// Health check
	http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})

	addr := net.JoinHostPort(*listenHost, strconv.Itoa(*port))

	if *tlsCert != "" && *tlsKey != "" {
		log.Printf("Relay server starting on %s (TLS)", addr)
		log.Printf("  Agent endpoint:      wss://%s/ws/agent", addr)
		log.Printf("  Controller endpoint: wss://%s/ws/controller", addr)
		if err := http.ListenAndServeTLS(addr, *tlsCert, *tlsKey, nil); err != nil {
			log.Fatalf("Server failed: %v", err)
		}
	} else {
		log.Printf("Relay server starting on %s (no TLS)", addr)
		log.Printf("  Agent endpoint:      ws://%s/ws/agent", addr)
		log.Printf("  Controller endpoint: ws://%s/ws/controller", addr)
		if err := http.ListenAndServe(addr, nil); err != nil {
			log.Fatalf("Server failed: %v", err)
		}
	}
}
