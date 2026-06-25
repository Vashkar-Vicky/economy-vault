#!/usr/bin/env bash
#
# Crash / durability test.
#
# Proves three things against a real, hard `kill -9` (SIGKILL) of both the app and
# MySQL, with the data directory on a persistent volume:
#
#   1. DURABILITY  - every COMMITted operation survives a hard crash + restart.
#   2. EXACTLY-ONCE ACROSS RESTART - a request retried after the crash applies once.
#   3. NO LOSS / NO DUP UNDER LOAD - with unique keys, replaying every key after a
#      mid-flight crash yields balance == count*amount exactly. In-flight requests
#      that were rolled back get applied on replay (no loss); committed ones are
#      replayed as no-ops (no duplication). The ledger invariant SUM(delta)==balance
#      is asserted directly in the DB.
#
# Usage:  ./test/crash_test.sh        (run from the repo root; needs docker compose)

set -u
BASE="${BASE_URL:-http://localhost:8088}"
N="${LOAD_COUNT:-150}"
RUN="$(date +%s)"
PA="crashA-$RUN"
PB="crashB-$RUN"
FAILS=0

red()   { printf '\033[31m%s\033[0m\n' "$*"; }
green() { printf '\033[32m%s\033[0m\n' "$*"; }
info()  { printf '\033[36m== %s\033[0m\n' "$*"; }

assert_eq() { # desc expected actual
  if [ "$2" = "$3" ]; then green "PASS: $1 ($3)"; else red "FAIL: $1 — expected $2, got $3"; FAILS=$((FAILS+1)); fi
}

balance() { curl -s --max-time 5 "$BASE/v1/wallets/$1" | grep -o '"balance":[0-9-]*' | head -1 | cut -d: -f2; }
inv_has() { curl -s --max-time 5 "$BASE/v1/wallets/$1" | grep -o "\"$2\"" | head -1; }

http_code() { # method path body key  -> prints status code (000 on connection failure)
  local method=$1 path=$2 body=$3 key=$4
  curl -s -o /dev/null -w '%{http_code}' --max-time 3 -X "$method" \
    ${key:+-H "Idempotency-Key: $key"} \
    ${body:+-d "$body"} "$BASE$path" 2>/dev/null || echo 000
}

credit_until_ok() { # player key amount
  local code
  for _ in $(seq 1 60); do
    code=$(http_code POST "/v1/wallets/$1/credit" "{\"amount\":$3,\"reason\":\"load\"}" "$2")
    [ "$code" = "200" ] && return 0
    sleep 0.3
  done
  red "  giving up applying key $2 (last code $code)"; return 1
}

wait_health() {
  for _ in $(seq 1 90); do
    [ "$(http_code GET /healthz '' '')" = "200" ] && return 0
    sleep 1
  done
  red "service never became healthy"; exit 2
}

db() { docker compose exec -T db mysql -uroot -prootpw -N -B coinkeep -e "$1" 2>/dev/null; }

# ---------------------------------------------------------------------------
info "Fresh stack"
docker compose up -d --build >/dev/null 2>&1
wait_health

# --- Phase 1: commit known state, then hard-crash BOTH app and db -----------
info "Phase 1: commit credit(100) + purchase(sword,30), then SIGKILL app+db"
credit_until_ok "$PA" "kc-$RUN" 100
http_code POST "/v1/wallets/$PA/purchase" '{"itemId":"sword","price":30}' "kp-$RUN" >/dev/null
assert_eq "balance before crash" 70 "$(balance "$PA")"

docker compose kill -s SIGKILL app db >/dev/null 2>&1
green "  hard-killed app + db (kill -9 equivalent)"
docker compose up -d db >/dev/null 2>&1
docker compose up -d app >/dev/null 2>&1
wait_health

info "Phase 1 assertions after restart"
assert_eq "committed balance survived hard crash" 70 "$(balance "$PA")"
assert_eq "committed item survived hard crash" '"sword"' "$(inv_has "$PA" sword)"

# Retry the SAME credit/purchase keys after the crash: must be exactly-once.
credit_until_ok "$PA" "kc-$RUN" 100
http_code POST "/v1/wallets/$PA/purchase" '{"itemId":"sword","price":30}' "kp-$RUN" >/dev/null
assert_eq "retry after restart did not double-apply" 70 "$(balance "$PA")"

# --- Phase 2: load + mid-flight crash + replay-to-reconcile -----------------
info "Phase 2: $N unique-key credits(1) in flight, SIGKILL app mid-burst, replay all"
(
  for k in $(seq 1 "$N"); do
    http_code POST "/v1/wallets/$PB/credit" '{"amount":1,"reason":"load"}' "load-$RUN-$k" >/dev/null &
    if (( k % 20 == 0 )); then wait; fi
  done
  wait
) &
LOAD_PID=$!

sleep 0.4
docker compose kill -s SIGKILL app >/dev/null 2>&1
green "  hard-killed app mid-flight"
wait "$LOAD_PID" 2>/dev/null
docker compose up -d app >/dev/null 2>&1
wait_health

info "Phase 2 reconcile: replay every key until each returns 200"
ok=0
for k in $(seq 1 "$N"); do
  if credit_until_ok "$PB" "load-$RUN-$k" 1; then ok=$((ok+1)); fi
done
assert_eq "all $N keys reconciled" "$N" "$ok"
assert_eq "balance == count (no loss, no duplication)" "$N" "$(balance "$PB")"

# --- Ledger invariant: balance must equal the sum of ledger deltas ----------
info "Ledger invariant SUM(delta) == balance (authoritative audit trail)"
assert_eq "PA ledger sum == balance" "$(db "SELECT balance FROM wallets WHERE player_id='$PA'")" \
                                     "$(db "SELECT COALESCE(SUM(delta),0) FROM ledger_entries WHERE player_id='$PA'")"
assert_eq "PB ledger sum == balance" "$(db "SELECT balance FROM wallets WHERE player_id='$PB'")" \
                                     "$(db "SELECT COALESCE(SUM(delta),0) FROM ledger_entries WHERE player_id='$PB'")"

echo
if [ "$FAILS" -eq 0 ]; then green "ALL CRASH/DURABILITY ASSERTIONS PASSED"; exit 0; else red "$FAILS assertion(s) FAILED"; exit 1; fi
