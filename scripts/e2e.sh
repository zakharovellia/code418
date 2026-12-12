#!/usr/bin/env bash
# End-to-end check with the mock provider: no network, no API keys.
# Covers: task via API → worker → coordinator review (other model family) → auto-merge; ask_human pause/resume; secret request,
# encrypted storage, env injection and redaction; repo creation; MCP plugin.
set -euo pipefail
BIN=${BIN:-/tmp/code418-bin}
export CODE418_HOME=$(mktemp -d)
PORT=4199
trap 'kill $SRV 2>/dev/null || true; rm -rf "$CODE418_HOME"' EXIT

REPO=$CODE418_HOME/repo
mkdir -p "$REPO" && git -C "$REPO" init -q -b main && git -C "$REPO" -c user.email=t@t -c user.name=t commit -q --allow-empty -m init
git -C "$REPO" config user.email t@t && git -C "$REPO" config user.name t

mkdir -p "$CODE418_HOME/config"
cat > "$CODE418_HOME/config/config.json" <<EOF
{ "http": {"host": "127.0.0.1", "port": $PORT}, "slots": 2, "lease_ttl_sec": 8, "max_steps": 20, "max_attempts": 3,
  "coordinator": {"mode": "llm"},
  "models": {"coordinator": ["mock/coord"], "worker": ["mock/coord", "mock/alpha"]},
  "repos": {"demo": {"path": "$REPO", "base": "main"}} }
EOF

$BIN serve > "$CODE418_HOME/serve.log" 2>&1 &
SRV=$!
for i in $(seq 50); do grep -q token= "$CODE418_HOME/serve.log" 2>/dev/null && break; sleep 0.2; done
TOK=$(cat "$CODE418_HOME/config/admin.token")
H=(-s -H "authorization: Bearer $TOK" -H "content-type: application/json")
U=http://127.0.0.1:$PORT

state() { curl "${H[@]}" "$U/api/tasks/$1" | python3 -c 'import sys,json; print(json.load(sys.stdin)["state"])'; }
wait_state() { for i in $(seq 100); do s=$(state "$1"); [ "$s" = "$2" ] && return 0; sleep 0.3; done; echo "FAIL: $1 is $s, want $2"; tail -30 "$CODE418_HOME/serve.log"; exit 1; }
open_q() { curl "${H[@]}" "$U/api/state" | python3 -c 'import sys,json; q=json.load(sys.stdin)["questions"]; print(q[0]["key"] if q else "")'; }

echo "1) happy path"
curl "${H[@]}" -X POST "$U/api/tasks" -d '{"repo":"demo","title":"add mock file","external_id":"ext-1"}' > /dev/null
code=$(curl "${H[@]}" -o /dev/null -w '%{http_code}' -X POST "$U/api/tasks" -d '{"repo":"demo","title":"add mock file","external_id":"ext-1"}')
[ "$code" = 200 ] || { echo "FAIL: idempotent create returned $code"; exit 1; }
wait_state T-1 merged
git -C "$REPO" log --oneline main | grep -q "mock change" || { echo "FAIL: main has no mock commit"; exit 1; }
L=$(curl "${H[@]}" "$U/api/log?limit=500" | python3 -c 'import sys,json; [print(e["kind"], e["text"]) for e in json.load(sys.stdin)]')
echo "$L" | grep -q '^tool get_diff .*T-1' || { echo "FAIL: coordinator did not read the diff"; exit 1; }
echo "$L" | grep -q 'worker started on mock/alpha' || { echo "FAIL: worker must skip the coordinator family (mock/coord)"; exit 1; }
echo "   merged after the coordinator read the diff; worker on mock/alpha, mock/coord skipped as the coordinator's family"

echo "2) ask_human → gate → answer → resume"
git -C "$REPO" rm -q MOCK.md && git -C "$REPO" commit -qm "reset"
curl "${H[@]}" -X POST "$U/api/tasks" -d '{"repo":"demo","title":"needs a decision [ask]"}' > /dev/null
wait_state T-2 gate
Q=$(open_q); curl "${H[@]}" -X POST "$U/api/questions/$Q/answer" -d '{"answer":"1"}' > /dev/null
wait_state T-2 merged
echo "   $Q answered, resumed, merged"

echo "3) secret: request → masked answer → env injection → redaction"
git -C "$REPO" rm -q MOCK.md && git -C "$REPO" commit -qm "reset"
curl "${H[@]}" -X POST "$U/api/tasks" -d '{"repo":"demo","title":"use a key [secret]"}' > /dev/null
wait_state T-3 gate
Q=$(open_q); curl "${H[@]}" -X POST "$U/api/questions/$Q/answer" -d '{"answer":"sk-SUPERSECRET-123"}' > /dev/null
wait_state T-3 merged
if grep -rq "sk-SUPERSECRET-123" "$CODE418_HOME/data" "$CODE418_HOME/serve.log" 2>/dev/null; then echo "FAIL: secret leaked to disk/logs"; exit 1; fi
curl "${H[@]}" "$U/api/log?limit=1000" | grep -q 'key is \[secret:demo_key\]' || { echo "FAIL: redacted output not found"; exit 1; }
echo "   value never on disk in plain text, output redacted"

echo "4) failure path: no commits → 3 attempts → failed"
curl "${H[@]}" -X POST "$U/api/tasks" -d '{"repo":"demo","title":"cannot do it [fail]"}' > /dev/null
wait_state T-4 failed
echo "   failed after 3 attempts, question raised: $(open_q)"

echo "5) hung agent: SIGSTOP → lease expires → reaper kills the process group → requeued; then abort"
curl "${H[@]}" -X POST "$U/api/tasks" -d '{"repo":"demo","title":"hangs [slow]"}' > /dev/null
wait_state T-5 running
sleep 1
PID=$(curl "${H[@]}" "$U/api/state" | python3 -c 'import sys,json; a=[x for x in json.load(sys.stdin)["agents"] if x["task_key"]=="T-5" and x["pid"]]; print(a[0]["pid"])')
kill -STOP -- "-$PID"
for i in $(seq 60); do curl "${H[@]}" "$U/api/log?limit=2000" | grep -q "lease_expired: reaper killed pgid $PID" && break; sleep 0.5; done
curl "${H[@]}" "$U/api/log?limit=2000" | grep -q "lease_expired: reaper killed pgid $PID" || { echo "FAIL: reaper did not fire"; exit 1; }
kill -0 "$PID" 2>/dev/null && { echo "FAIL: agent $PID still alive"; exit 1; }
echo "   reaper killed pgid $PID"
curl "${H[@]}" -X POST "$U/api/tasks/T-5/cancel" > /dev/null
wait_state T-5 aborted
sleep 4
curl "${H[@]}" "$U/api/state" | python3 -c 'import sys,json; a=[x for x in json.load(sys.stdin)["agents"] if x["task_key"]=="T-5"]; sys.exit(1 if a else 0)' || { echo "FAIL: T-5 agent survived abort"; exit 1; }
for i in $(seq 20); do kill -0 -- "-$PID" 2>/dev/null || break; sleep 0.2; done
kill -0 -- "-$PID" 2>/dev/null && { echo "FAIL: child process in group $PID survived"; exit 1; }
echo "   aborted, no agent or child process left"

echo "6) MCP plugin: secret → plugin env → tool call → redacted result"
curl "${H[@]}" -X PUT "$U/api/secrets/stub_key" -d '{"value":"stub-SECRET-987"}' > /dev/null
curl "${H[@]}" -X PUT "$U/api/plugins/search" -d "{\"command\":\"python3\",\"args\":[\"$(cd "$(dirname "$0")" && pwd)/mcp_search_stub.py\"],\"env\":{\"STUB_KEY\":\"{{secret:stub_key}}\"},\"roles\":[\"worker\"]}" > /dev/null
T=$(curl "${H[@]}" -X POST "$U/api/plugins/search/test")
echo "$T" | grep -q '"name":"search"' || { echo "FAIL: plugin test: $T"; exit 1; }
curl "${H[@]}" "$U/api/plugins" | grep -q '{{secret:stub_key}}' || { echo "FAIL: plugin list should show the handle"; exit 1; }
git -C "$REPO" rm -q MOCK.md && git -C "$REPO" commit -qm "reset"
curl "${H[@]}" -X POST "$U/api/tasks" -d '{"repo":"demo","title":"look it up [search]"}' > /dev/null
wait_state T-6 merged
L=$(curl "${H[@]}" "$U/api/log?limit=3000" | python3 -c 'import sys,json; [print(e["kind"], e["text"]) for e in json.load(sys.stdin)]')
echo "$L" | grep -q '^tool search__search' || { echo "FAIL: worker did not call the plugin tool"; exit 1; }
echo "$L" | grep -q 'results for golang mcp.*key=\[secret:plugin:stub_key\]' || { echo "FAIL: plugin output missing or not redacted"; echo "$L" | grep -i search; exit 1; }
if grep -rq "stub-SECRET-987" "$CODE418_HOME/data" "$CODE418_HOME/config" "$CODE418_HOME/serve.log" 2>/dev/null; then echo "FAIL: plugin secret leaked"; exit 1; fi
echo "   search__search called, result reached the worker, secret redacted"

echo "7) repo creation: PUT /api/repos with a missing path git-inits it"
NEW=$CODE418_HOME/newrepo
curl "${H[@]}" -X PUT "$U/api/repos/created" -d "{\"path\":\"$NEW\",\"base\":\"main\"}" > /dev/null
git -C "$NEW" rev-parse --verify main > /dev/null 2>&1 || { echo "FAIL: base branch not created"; exit 1; }
curl "${H[@]}" "$U/api/repos" | grep -q '"name":"created"' || { echo "FAIL: created repo not listed"; exit 1; }
curl "${H[@]}" -X DELETE "$U/api/repos/created" > /dev/null
echo "   created and removed $NEW"

echo "8) limits: read and update via the API"
curl "${H[@]}" "$U/api/limits" | grep -q '"max_steps":20' || { echo "FAIL: limits read"; exit 1; }
curl "${H[@]}" -X PUT "$U/api/limits" -d '{"max_steps":25,"max_attempts":4,"budget_day_usd":30,"budget_task_usd":3}' > /dev/null
curl "${H[@]}" "$U/api/limits" | grep -q '"max_attempts":4' || { echo "FAIL: limits not updated"; exit 1; }
curl "${H[@]}" "$U/api/limits" | grep -q '"budget_day_usd":30' || { echo "FAIL: budget_day_usd not updated"; exit 1; }
curl "${H[@]}" "$U/api/limits" | grep -q '"budget_task_usd":3' || { echo "FAIL: budget_task_usd not updated"; exit 1; }
grep -q '"max_steps": 25' "$CODE418_HOME/config/config.json" || { echo "FAIL: limits not persisted"; exit 1; }
grep -q '"day_usd": 30' "$CODE418_HOME/config/config.json" || { echo "FAIL: budget_day_usd not persisted"; exit 1; }
echo "   limits round-trip ok"

echo "9) manual coordinator restart: fresh session, queue keeps moving"
OLD=$(curl "${H[@]}" "$U/api/state" | python3 -c 'import sys,json; print([a["session_id"] for a in json.load(sys.stdin)["agents"] if a["role"]=="coordinator"][0])')
NEW=$(curl "${H[@]}" -X POST "$U/api/coordinator/restart" | python3 -c 'import sys,json; print(json.load(sys.stdin)["session_id"])')
[ -n "$NEW" ] && [ "$NEW" != "$OLD" ] || { echo "FAIL: coordinator session did not rotate ($OLD -> $NEW)"; exit 1; }
curl "${H[@]}" "$U/api/state" | python3 -c "import sys,json; a=[x for x in json.load(sys.stdin)['agents'] if x['role']=='coordinator']; assert len(a)==1 and a[0]['session_id']=='$NEW', a" || { echo "FAIL: state does not show the fresh coordinator"; exit 1; }
curl "${H[@]}" "$U/api/log?session=$OLD&limit=5" | grep -q '"id"' || { echo "FAIL: old session history lost"; exit 1; }
git -C "$REPO" rm -q MOCK.md && git -C "$REPO" commit -qm "reset"
curl "${H[@]}" -X POST "$U/api/tasks" -d '{"repo":"demo","title":"after restart"}' > /dev/null
wait_state T-7 merged
echo "   $OLD -> $NEW, queue still merges"

echo "10) task budget: editable after creation"
curl "${H[@]}" -X POST "$U/api/tasks" -d '{"repo":"demo","title":"budget edit","budget_usd":0.5}' > /dev/null
curl "${H[@]}" -X POST "$U/api/tasks/T-8/budget" -d '{"budget_usd":7}' | python3 -c 'import sys,json; b=json.load(sys.stdin)["budget_usd"]; assert b==7, b' || { echo "FAIL: budget not updated"; exit 1; }
curl "${H[@]}" "$U/api/tasks/T-8" | python3 -c 'import sys,json; b=json.load(sys.stdin)["budget_usd"]; assert b==7, b' || { echo "FAIL: budget not persisted"; exit 1; }
curl "${H[@]}" -X POST "$U/api/tasks/T-8/cancel" > /dev/null
echo "   T-8 budget 0.5 -> 7"

echo "11) repo PAT: worker git-token requests resolve without asking"
curl "${H[@]}" -X PUT "$U/api/repos/demo" -d "{\"path\":\"$REPO\",\"base\":\"main\",\"token\":\"repo-PAT-11\"}" > /dev/null
git -C "$REPO" rm -q MOCK.md && git -C "$REPO" commit -qm "reset"
curl "${H[@]}" -X POST "$U/api/tasks" -d '{"repo":"demo","title":"use repo token [git]"}' > /dev/null
wait_state T-9 merged
if grep -rq "repo-PAT-11" "$CODE418_HOME" 2>/dev/null; then echo "FAIL: repo PAT leaked to disk/logs"; exit 1; fi
curl "${H[@]}" "$U/api/state" | python3 -c 'import sys,json; q=[x for x in json.load(sys.stdin)["questions"] if x["task_key"]=="T-9"]; assert not q, q' || { echo "FAIL: T-9 left an open question"; exit 1; }
L=$(curl "${H[@]}" "$U/api/log?limit=3000" | python3 -c 'import sys,json; [print(e["kind"], e["text"]) for e in json.load(sys.stdin)]')
echo "$L" | grep -q '\[secret\] T-9' && { echo "FAIL: T-9 raised a secret question"; exit 1; }
echo "$L" | grep -q 'used the repository credential as github_token' || { echo "FAIL: repository credential not used"; exit 1; }
echo "$L" | grep -q '^result 11$' || { echo "FAIL: bash output is not the 11-char token length"; exit 1; }
echo "   worker got the repository PAT as github_token, no question, value never on disk"

echo "12) attachments: upload → bind → worker reads the file through its sandbox"
PAYLOAD=$CODE418_HOME/payload.txt
MARK="attachment-payload-$RANDOM-418"
printf 'payload marker: %s\n' "$MARK" > "$PAYLOAD"
HF=(-s -H "authorization: Bearer $TOK") # multipart: no forced content-type, curl sets the boundary
AID=$(curl "${HF[@]}" -F "file=@$PAYLOAD" "$U/api/attachments" | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')
curl "${H[@]}" -X POST "$U/api/tasks" -d "{\"repo\":\"demo\",\"title\":\"read the attachment [attach]\",\"attachment_ids\":[$AID]}" > /dev/null
wait_state T-10 merged
curl "${H[@]}" "$U/api/tasks/T-10" | python3 -c 'import sys,json; t=json.load(sys.stdin); assert t["attachments_count"]==1 and t["attachments"][0]["name"]=="payload.txt", t' || { echo "FAIL: task does not show the attachment"; exit 1; }
L=$(curl "${H[@]}" "$U/api/log?limit=3000" | python3 -c 'import sys,json; [print(e["kind"], e["text"]) for e in json.load(sys.stdin)]')
echo "$L" | grep -q "task-T-10/payload.txt" || { echo "FAIL: materialized path not in the log"; exit 1; }
echo "$L" | grep -q "$MARK" || { echo "FAIL: payload marker not in the log (worker did not read the file)"; exit 1; }
echo "   uploaded #$AID, worker read task-T-10/payload.txt read-only, task merged"

echo "OK"
