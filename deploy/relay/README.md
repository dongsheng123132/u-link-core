# Self-hosted U-Link relay (Docker)

10-minute deployment on a small Linux VPS or an internal server.

```bash
cd deploy/relay
cp .env.example .env
# edit .env: long random AGENT_TOKEN / CONTROLLER_TOKEN

mkdir -p tls
openssl req -x509 -newkey rsa:2048 -nodes -days 365 \
  -keyout tls/key.pem -out tls/cert.pem -subj "/CN=relay.example.com" \
  -addext "subjectAltName=DNS:relay.example.com" # replace with your relay hostname
openssl x509 -in tls/cert.pem -noout -fingerprint -sha256

# Pin the printed fingerprint on each client when using this self-signed cert.
docker compose up -d --build
curl -k https://127.0.0.1:8900/health   # ok
```

`AGENT_TOKEN` and `CONTROLLER_TOKEN` must be non-placeholder values; relay refuses
to start with the example placeholders or with an empty token. On a
non-loopback listener each must be at least 16 characters, TLS is required, and
device-key enforcement must stay on.

The compose file stores device public keys in the `relay_data` named volume at
`/data/state.json` (mode 0600, atomic write). After a restart or container
upgrade, already-paired devices reconnect with their Ed25519 key and need no
new 6-digit pairing code. Back up the volume before moving hosts:

```bash
# compose creates a volume named <project>_relay_data (inspect with: docker volume ls | grep relay_data)
RELAY_VOL="$(docker volume ls -q | grep 'relay_data$' | head -1)"
docker run --rm -v "$RELAY_VOL":/data -v "$PWD":/backup alpine \
  tar czf /backup/relay-state-$(date +%F).tgz -C /data .
```

Pending enrollment codes and live connections are intentionally not persisted.
Upgrading an older memory-only relay requires one re-pair per device; after that
the bindings survive restarts.
```

Point agents at `wss://<host>:8900` and the operator CLI at the same URL with
`CONTROLLER_TOKEN`.

## Hardening

- Keep `CONTROLLER_TOKEN` secret; use one relay per organization/tenant.
- Use a real TLS certificate (or pin the self-signed fingerprint on clients).
- Do not expose the relay to the public internet unless you accept the abuse risk.
- Device-key enforcement is enabled by default. Keep `REQUIRE_DEVICE_KEYS=1`;
  the relay refuses a non-loopback listener without both device keys and TLS.
  For a temporary legacy migration, keep the listener bound to loopback.
- If using the generated self-signed certificate, set `ULINK_TLS_PIN` on every
  agent and controller using the SHA-256 fingerprint from `openssl x509`, shared
  over a trusted channel. Public CA certificates use normal verification.
- Back up the `relay_data` volume (`/data/state.json` holds the bound device public keys). Pending enrollments and live connections are in memory by design.

## Health / logs

```bash
docker compose logs -f relay
docker compose restart relay
```
