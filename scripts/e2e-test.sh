#!/usr/bin/env bash
# End-to-end smoke test for v0.6: relay + agent + controller in one process tree.
# Covers: token gate, pairing, MCP tools, push/pull, output cap, timeout,
# offline error code, relay restart without re-pairing, and durable revocation.
# Usage: ./scripts/e2e-test.sh
set -euo pipefail
cd "$(dirname "$0")/.."

PORT="${PORT:-18999}"
AGENT_TOKEN="ulink-e2e-agent-token-3f9a2c"
CTL_TOKEN="ulink-e2e-controller-token-7b1d4e"
WORK="$(mktemp -d)"
export ULINK_HOME="$WORK/ctl"   # keep CLI config/audit out of the real ~/.ulink
RELAY_PID=""
AGENT_PID=""

cleanup() {
  if [ -n "${AGENT_PID:-}" ]; then kill "$AGENT_PID" 2>/dev/null || true; wait "$AGENT_PID" 2>/dev/null || true; fi
  if [ -n "${RELAY_PID:-}" ]; then kill "$RELAY_PID" 2>/dev/null || true; wait "$RELAY_PID" 2>/dev/null || true; fi
  rm -rf "$WORK"
}
trap cleanup EXIT

fail() {
  echo "FAIL: $*" >&2
  for f in "$WORK"/*.log "$WORK"/*.json; do
    [ -f "$f" ] && { echo "--- $f ---" >&2; tail -40 "$f" >&2; }
  done
  exit 1
}

wait_server() {
  for _ in $(seq 1 60); do
    if ! kill -0 "$RELAY_PID" 2>/dev/null; then
      echo "relay exited" >&2
      tail -40 "$WORK/relay.log" >&2 || true
      return 1
    fi
    if curl -fsS "http://127.0.0.1:$PORT/health" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.25
  done
  return 1
}

wait_code() {
  local log="$1"
  for _ in $(seq 1 40); do
    local code
    code="$(grep -o 'Enrollment code: [0-9]\{6\}' "$log" 2>/dev/null | tail -1 | awk '{print $3}' || true)"
    if [ -n "$code" ]; then
      echo "$code"
      return 0
    fi
    sleep 0.5
  done
  return 1
}

wait_online() {
  local dev="$1"
  for _ in $(seq 1 40); do
    if "$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" devices 2>/dev/null | grep -q "$dev"; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}

echo "== build =="
go build -o "$WORK/server" ./cmd/server
go build -o "$WORK/agent" ./cmd/agent
go build -o "$WORK/ulink" ./cmd/ulink
UL="$WORK/ulink"

echo "== token gate =="
if AGENT_TOKEN="" CONTROLLER_TOKEN="$CTL_TOKEN" "$WORK/server" -port "$((PORT+1))" -state-file "$WORK/negative.json" >"$WORK/neg-empty.log" 2>&1; then
  fail "relay started with empty AGENT_TOKEN"
fi
if AGENT_TOKEN="REPLACE_WITH_AGENT_TOKEN" CONTROLLER_TOKEN="$CTL_TOKEN" "$WORK/server" -port "$((PORT+1))" -state-file "$WORK/negative.json" >"$WORK/neg-placeholder.log" 2>&1; then
  fail "relay started with placeholder AGENT_TOKEN"
fi
if AGENT_TOKEN="short-token" CONTROLLER_TOKEN="$CTL_TOKEN" "$WORK/server" -listen 0.0.0.0 -port "$((PORT+1))" -state-file "$WORK/negative.json" >"$WORK/neg-short.log" 2>&1; then
  fail "relay started non-loopback with short AGENT_TOKEN"
fi
grep -q "at least 16 characters" "$WORK/neg-short.log" || fail "short-token error message missing"

echo "== start relay on :$PORT (durable state) =="
AGENT_TOKEN="$AGENT_TOKEN" CONTROLLER_TOKEN="$CTL_TOKEN" REQUIRE_DEVICE_KEYS=1 \
  "$WORK/server" -port "$PORT" -state-file "$WORK/state.json" > "$WORK/relay.log" 2>&1 &
RELAY_PID=$!
wait_server || fail "relay did not become healthy"

echo "== start agent (enrollment code flow) =="
"$WORK/agent" --server "ws://127.0.0.1:$PORT" --token "$AGENT_TOKEN" --id e2e-device \
  --key-file "$WORK/device.key" > "$WORK/agent.log" 2>&1 &
AGENT_PID=$!
CODE="$(wait_code "$WORK/agent.log")" || fail "no enrollment code appeared"
echo "   enrollment code: $CODE"

echo "== approve enrollment =="
"$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" pair approve "$CODE" > "$WORK/approve.log" 2>&1 || fail "approve failed"
wait_online e2e-device || fail "device not online after approve"

echo "== run a command =="
"$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" --json \
  run e2e-device -- "echo u-link-e2e-ok" > "$WORK/run.log" 2>&1 || fail "run failed"
grep -q "u-link-e2e-ok" "$WORK/run.log" || fail "unexpected run output"

echo "== push / pull =="
printf 'u-link-e2e-payload-%s\n' "$(date +%s)" > "$WORK/push-src.txt"
"$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" --json push e2e-device \
  "$WORK/push-src.txt" "$WORK/remote/e2e-pushed.txt" > "$WORK/push.log" 2>&1 || fail "push failed"
"$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" --json pull e2e-device \
  "$WORK/remote/e2e-pushed.txt" "$WORK/pull-dst.txt" > "$WORK/pull.log" 2>&1 || fail "pull failed"
cmp "$WORK/push-src.txt" "$WORK/pull-dst.txt" || fail "push/pull content differs"

echo "== file roots negative: push outside allowed roots is rejected =="
set +e
"$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" --json push e2e-device \
  "$WORK/push-src.txt" "/etc/ulink-e2e-outside-$$.txt" > "$WORK/push-outside.json" 2>&1
RC=$?
set -e
[ "$RC" -ne 0 ] || fail "push outside file roots unexpectedly succeeded"
grep -q "outside allowed file roots" "$WORK/push-outside.json" || fail "missing file-roots rejection message"

echo "== output cap (200 KiB output) =="
"$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" --json run e2e-device \
  -- "yes 0123456789 | head -c 200000" > "$WORK/trunc.json" 2>&1 || fail "large output run failed"
python3 - "$WORK/trunc.json" <<'PY' || fail "output cap assertion failed"
import json, sys
env = json.load(open(sys.argv[1]))
assert env.get("ok"), env
d = env["data"]
assert d.get("truncated") is True, d.keys()
assert int(d.get("total_bytes", 0)) >= 200000, d.get("total_bytes")
assert len(d["stdout"]) <= 33000, len(d["stdout"])
assert "truncated" in d["stdout"]
print("   truncated: total_bytes=%s kept_stdout=%s" % (d["total_bytes"], len(d["stdout"])))
PY

echo "== timeout_sec=2 on compound child process tree =="
START_TS="$(python3 -c 'import time; print(time.time())')"
set +e
"$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" --json run e2e-device \
  --timeout-sec 2 -- "sleep 20; echo after-timeout" > "$WORK/timeout.json" 2> "$WORK/timeout.err"
RC=$?
set -e
ELAPSED="$(python3 - "$START_TS" <<'PY'
import sys, time
print(time.time() - float(sys.argv[1]))
PY
)"
[ "$RC" -eq 5 ] || fail "timeout run exit=$RC, want 5"
python3 - "$WORK/timeout.json" "$ELAPSED" <<'PY' || fail "timeout assertion failed"
import json, sys
env = json.load(open(sys.argv[1]))
assert env.get("ok") is False, env
assert env.get("error", {}).get("code") == "timeout", env
elapsed = float(sys.argv[2])
assert elapsed < 8, elapsed
print("   timed out in %.2fs" % elapsed)
PY

echo "== offline device error code =="
set +e
"$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" --json run no-such-device -- "echo hi" > "$WORK/offline.json" 2> "$WORK/offline.err"
RC=$?
set -e
[ "$RC" -eq 3 ] || fail "offline run exit=$RC, want 3"
python3 - "$WORK/offline.json" <<'PY' || fail "offline error assertion failed"
import json, sys
env = json.load(open(sys.argv[1]))
assert env.get("ok") is False, env
assert env.get("error", {}).get("code") == "device_not_found", env
PY

echo "== doctor --json reports failure honestly =="
set +e
"$UL" --relay "ws://127.0.0.1:1" --token "$CTL_TOKEN" --json doctor > "$WORK/doctor-bad.json" 2> "$WORK/doctor-bad.err"
RC=$?
set -e
[ "$RC" -ne 0 ] || fail "doctor on unreachable relay returned exit 0"
python3 - "$WORK/doctor-bad.json" <<'PY' || fail "doctor JSON assertion failed"
import json, sys
env = json.load(open(sys.argv[1]))
assert env.get("ok") is False, env
assert env.get("error"), env
PY

echo "== audit redaction (run command containing a secret-shaped value) =="
AUDIT_SECRET="e2e_$(date +%s)_supersecret"
"$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" --json run e2e-device -- "echo token=$AUDIT_SECRET" > "$WORK/audit-run.json" 2>&1 || fail "secret-shaped run failed"
if grep -q "$AUDIT_SECRET" "$ULINK_HOME/audit.jsonl" 2>/dev/null; then
  fail "audit.jsonl leaked a secret-shaped command argument"
fi
grep -q '"action":"run"' "$ULINK_HOME/audit.jsonl" 2>/dev/null || fail "audit entry missing"

echo "== MCP stdio: tools + devices + run + doctor + push/pull =="
{
  printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"initialize"}'
  printf '%s\n' '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'
  printf '%s\n' '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ulink_devices","arguments":{}}}'
  printf '%s\n' '{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"ulink_run","arguments":{"device":"e2e-device","command":"echo mcp-e2e-ok"}}}'
  printf '%s\n' '{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"ulink_doctor","arguments":{}}}'
  printf '{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"ulink_push","arguments":{"device":"e2e-device","local_path":"%s","remote_path":"%s"}}}\n' "$WORK/push-src.txt" "$WORK/remote/mcp-pushed.txt"
  printf '{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"ulink_pull","arguments":{"device":"e2e-device","remote_path":"%s","local_path":"%s"}}}\n' "$WORK/remote/mcp-pushed.txt" "$WORK/mcp-pulled.txt"
} | "$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" mcp > "$WORK/mcp.jsonl" 2> "$WORK/mcp.err" || fail "mcp command failed"
python3 - "$WORK/mcp.jsonl" "$WORK/push-src.txt" <<'PY' || fail "MCP assertion failed"
import json, sys
lines = [json.loads(l) for l in open(sys.argv[1]) if l.strip()]
assert len(lines) == 7, len(lines)
tools = lines[1]["result"]["tools"]
names = {t["name"] for t in tools}
assert len(names) == 8, sorted(names)
assert {"ulink_screenshot","ulink_push","ulink_pull","ulink_type","ulink_doctor"} <= names
dev_text = lines[2]["result"]["content"][0]["text"]
assert "e2e-device" in dev_text
run_text = lines[3]["result"]["content"][0]["text"]
assert "mcp-e2e-ok" in run_text and "exit_code=0" in run_text, run_text
doc = lines[4]["result"]
assert not doc.get("isError"), doc
doc_json = json.loads(doc["content"][0]["text"])
assert doc_json.get("ok") is True and doc_json.get("relay_ok") is True, doc_json
for n in (5, 6):
    r = lines[n]["result"]
    assert not r.get("isError"), r
    data = json.loads(r["content"][0]["text"])
    assert data.get("bytes", 0) == len(open(sys.argv[2], "rb").read()), data
PY
cmp "$WORK/push-src.txt" "$WORK/mcp-pulled.txt" || fail "MCP push/pull content differs"

if [ "$(uname -s)" = "Darwin" ] || [ "${E2E_SCREENSHOT:-0}" = "1" ]; then
  echo "== MCP screenshot: JPEG image block, capped =="
  printf '%s\n' '{"jsonrpc":"2.0","id":1,"method":"initialize"}' \
    '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ulink_screenshot","arguments":{"device":"e2e-device","max_width":900}}}' \
    | "$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" mcp > "$WORK/mcp-shot.jsonl" 2> "$WORK/mcp-shot.err" || fail "mcp screenshot call failed"
  python3 - "$WORK/mcp-shot.jsonl" <<'PY' || fail "MCP screenshot assertion failed"
import base64, json, sys
lines = [json.loads(l) for l in open(sys.argv[1]) if l.strip()]
assert len(lines) == 2, len(lines)
res = lines[1]["result"]
assert not res.get("isError"), res
blocks = res["content"]
img = next(b for b in blocks if b.get("type") == "image")
assert img.get("mimeType") == "image/jpeg", img.keys()
raw = base64.b64decode(img["data"])
assert raw[:2] == b"\xff\xd8", raw[:4]
assert len(raw) <= 1536 * 1024, len(raw)
meta = next(b for b in blocks if b.get("type") == "text")
md = json.loads(meta["text"])
assert md["width"] <= 900, md
assert "untrusted" in md["note"], md
print("   screenshot: %dx%d, %d bytes" % (md["width"], md["height"], len(raw)))
PY
fi

echo "== relay restart: device reconnects without a new pairing code =="
kill "$RELAY_PID"; wait "$RELAY_PID" || true; RELAY_PID=""
AGENT_TOKEN="$AGENT_TOKEN" CONTROLLER_TOKEN="$CTL_TOKEN" REQUIRE_DEVICE_KEYS=1 \
  "$WORK/server" -port "$PORT" -state-file "$WORK/state.json" >> "$WORK/relay.log" 2>&1 &
RELAY_PID=$!
wait_server || fail "relay did not restart"
wait_online e2e-device || fail "device did not auto-reconnect after relay restart"
"$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" --json run e2e-device -- "echo after-restart-ok" > "$WORK/after-restart.log" 2>&1 || fail "run after restart failed"
grep -q "after-restart-ok" "$WORK/after-restart.log" || fail "unexpected output after restart"
python3 - "$WORK/state.json" <<'PY' || fail "state file permission/corruption assertion failed"
import json, os, stat, sys
p = sys.argv[1]
st = os.stat(p)
assert stat.S_IMODE(st.st_mode) == 0o600, oct(stat.S_IMODE(st.st_mode))
d = json.load(open(p))
assert "e2e-device" in d.get("device_keys", {}), d.keys()
PY

echo "== revoke + restart: revoked key must not come back =="
"$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" pair revoke e2e-device > "$WORK/revoke.log" 2>&1 || fail "revoke failed"
kill "$AGENT_PID" 2>/dev/null || true; wait "$AGENT_PID" 2>/dev/null || true; AGENT_PID=""
kill "$RELAY_PID"; wait "$RELAY_PID" || true; RELAY_PID=""
AGENT_TOKEN="$AGENT_TOKEN" CONTROLLER_TOKEN="$CTL_TOKEN" REQUIRE_DEVICE_KEYS=1 \
  "$WORK/server" -port "$PORT" -state-file "$WORK/state.json" >> "$WORK/relay.log" 2>&1 &
RELAY_PID=$!
wait_server || fail "relay did not restart after revoke"
"$WORK/agent" --server "ws://127.0.0.1:$PORT" --token "$AGENT_TOKEN" --id e2e-device \
  --key-file "$WORK/device.key" > "$WORK/agent-after-revoke.log" 2>&1 &
AGENT_PID=$!
CODE2="$(wait_code "$WORK/agent-after-revoke.log")" || fail "revoked device was not asked to re-enroll"
[ -n "$CODE2" ] || fail "no new enrollment code after revoke"
if "$UL" --relay "ws://127.0.0.1:$PORT" --token "$CTL_TOKEN" devices 2>/dev/null | grep -q "e2e-device"; then
  fail "revoked device is online without a new approval"
fi

echo "PASS: token gate + pairing + run + push/pull + file-roots negative + output cap + timeout tree + offline code + MCP tools/files/doctor + audit redaction + durable restart + durable revoke"
