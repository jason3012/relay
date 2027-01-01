#!/bin/bash
# Drives Relay on the local cluster. Usage: check.sh doctor|drive
set -euo pipefail
cd "$(dirname "$0")/../../.."
export KUBECONFIG="$PWD/.kube/config"
api=http://localhost:18080 demo=http://localhost:18081
evidence=".kube/evidence/$(date +%Y%m%d-%H%M%S)"

fail() { echo "FAIL: $*" >&2; exit 1; }
ok() { echo "ok: $*"; }

# call NAME STATUS METHOD PATH [BODY] saves the response and checks its status.
call() {
  local got
  got=$(curl -sS -m 20 -o "$evidence/$1.json" -w '%{http_code}' -X "$3" \
    -H 'Authorization: Bearer local-development-key' "$api/v1$4" ${5:+-d "$5"}) || fail "$1: no answer"
  [ "$got" = "$2" ] || fail "$1: status $got, want $2: $(cat "$evidence/$1.json")"
}
field() { jq -r "$2" "$evidence/$1.json"; }
tell() { curl -sSf -m 30 -X POST "$demo/$1" -d "$2" >/dev/null || fail "the demo refused $1"; }
# until_true WHAT COMMAND... tries for 30 seconds.
until_true() {
  local what=$1 try; shift
  for try in $(seq 60); do "$@" && { ok "$what"; return; }; sleep 0.5; done
  fail "gave up waiting: $what"
}

doctor() {
  kind get clusters 2>/dev/null | grep -qx relay || fail "there is no cluster, run make up"
  local image component
  image=$(docker image inspect relay:dev --format '{{.Id}}')
  for component in api scheduler worker; do
    kubectl rollout status "deployment/relay-$component" --timeout 60s >/dev/null || fail "$component is not ready"
    [ "$(kubectl get deployment "relay-$component" -o jsonpath='{.spec.template.metadata.annotations.imageID}')" = "$image" ] ||
      fail "$component runs an old image, run make up"
  done
  curl -sSf -m 5 "$api/healthz" >/dev/null || fail "the API does not answer"
  # A customer that does not exist: 404 means the key was accepted.
  [ "$(curl -sS -m 5 -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer local-development-key' \
    "$api/v1/customers/nobody/endpoints")" = 404 ] || fail "the API refuses the local key"
  ok "ready to drive"
}

delivered() { curl -sS "$demo/stats" >"$evidence/stats.json" && jq -e '.sending == false and .confirmed == 20 and .delivered == 40' "$evidence/stats.json" >/dev/null; }
state_is() { call "$1" 200 GET "/customers/$customer/events/$event" && jq -e --arg e "$endpoint" --arg s "$2" '.deliveries[] | select(.endpoint_id == $e) | .state == $s' "$evidence/$1.json" >/dev/null; }

drive() {
  doctor
  mkdir -p "$evidence"
  trap 'result=$?; scripts/reset.sh || { echo "could not put back the normal settings, run make up" >&2; exit 1; }; exit $result' EXIT
  helm upgrade relay charts/relay --reset-then-reuse-values --wait --timeout 3m \
    --set clockSpeed=1 --set allowPrivateAddresses=10.96.0.0/12 >/dev/null
  kubectl exec postgres-0 -- psql -U relay -qc 'SET client_min_messages = warning' -c 'TRUNCATE customers CASCADE'
  until_true "the demo has one customer with two endpoints" curl -sf -m 30 -o /dev/null -X POST "$demo/setup" -d '{"customers": 1, "answer_millis": 20}'
  customer=$(kubectl exec postgres-0 -- psql -U relay -Atc 'SELECT id FROM customers')

  # Delivery
  tell send '{"events": 20, "senders": 4, "end": 1}'
  until_true "20 events reached both endpoints" delivered
  [ "$(field stats .bad_signatures)" = 0 ] || fail "some signatures did not match"
  ok "every signature matched"
  local body='{"key": "check-1", "type": "invoice.paid", "data": {"invoice": 1}}'
  call first 201 POST "/customers/$customer/events" "$body"
  call repeat 200 POST "/customers/$customer/events" "$body"
  event=$(field first .id)
  [ "$event" = "$(field repeat .id)" ] || fail "the same key gave two events"
  ok "the same key gave the same event"

  # Replay
  call endpoints 200 GET "/customers/$customer/endpoints"
  endpoint=$(field endpoints '.. | objects | select(.url? // "" | endswith("/0")) | .id')
  tell mode '{"first": 0, "end": 1, "mode": "down"}'
  call broken 201 POST "/customers/$customer/events" '{"key": "check-2", "type": "invoice.paid", "data": {"invoice": 2}}'
  event=$(field broken .id)
  call disable 200 POST "/customers/$customer/endpoints/$endpoint/disable"
  until_true "a disabled endpoint's delivery is on the failed list" state_is failed failed
  local range='{"from": "2020-01-01T00:00:00Z", "to": "2100-01-01T00:00:00Z"}'
  call refused 409 POST "/customers/$customer/endpoints/$endpoint/replay" "$range"
  ok "replay is refused while disabled"
  tell mode '{"first": 0, "end": 1, "mode": "healthy"}'
  call enable 200 POST "/customers/$customer/endpoints/$endpoint/enable"
  call replay 202 POST "/customers/$customer/endpoints/$endpoint/replay" "$range"
  until_true "the replayed delivery arrived" state_is replayed succeeded

  # URL safety
  local n=0 url
  for url in http://127.0.0.1/ http://169.254.169.254/latest/meta-data/ http://192.168.1.1/ http://10.0.0.1/ 'http://[::1]/'; do
    n=$((n + 1))
    call "private-$n" 400 POST "/customers/$customer/endpoints" "{\"url\": \"$url\", \"event_types\": [\"*\"]}"
  done
  ok "$n private addresses were refused"
  echo "PASS, responses are in $evidence"
}

case "${1:-}" in
  doctor | drive) "$1" ;;
  *) echo "usage: check.sh doctor|drive" >&2; exit 2 ;;
esac
