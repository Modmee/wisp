#!/usr/bin/env bash
# End-to-end test of the Linux package, tests (a)-(e). Writes a report with every command and its output.
#   tools/test-linux.sh PACKAGE.tar.gz REPORT.txt
# env: OPENROUTER_KEY_FILE  a KEY=VALUE file holding OPENROUTER_API_KEY (read into this process only, never printed)
#      PORT (default: first free port in 47400-47999), IDLE seconds of idle network watch (default 300),
#      MODEL (default openai/gpt-4o-mini)
set -uo pipefail
PKG=$(readlink -f "$1"); REPORT=$(readlink -f "$2")
ROOT=$(cd "$(dirname "$0")/.." && pwd)
IDLE=${IDLE:-300}
MODEL=${MODEL:-openai/gpt-4o-mini}
T=$(mktemp -d /tmp/wisp-e2e.XXXXXX)
export HOME="$T/home"; mkdir -p "$HOME"
DATA="$T/data"
: > "$REPORT"
FAILS=0
log() { printf '%s\n' "$*" | tee -a "$REPORT"; }
run() { log "\$ $*"; "$@" 2>&1 | tee -a "$REPORT"; return "${PIPESTATUS[0]}"; }
verdict() { if [ "$2" = 0 ]; then log "RESULT ($1): PASS"; else log "RESULT ($1): FAIL"; FAILS=$((FAILS+1)); fi; log ""; }

if [ -z "${PORT:-}" ]; then
  for p in $(seq 47400 47999); do ss -ltn "( sport = :$p )" | grep -q LISTEN || { PORT=$p; break; }; done
fi
KEY=""
if [ -n "${OPENROUTER_KEY_FILE:-}" ]; then
  KEY=$(grep -m1 '^OPENROUTER_API_KEY=' "$OPENROUTER_KEY_FILE" | cut -d= -f2- | sed -e 's/^["'\'']//' -e 's/["'\'']$//')
fi

log "Wisp desktop package end-to-end test"
log "date: $(date -u +%FT%TZ)   package: $(basename "$PKG")   sha256: $(sha256sum "$PKG" | cut -c1-64)"
log "temp dir: $T   HOME=$HOME   data: $DATA   port: $PORT   model: $MODEL   key present: $([ -n "$KEY" ] && echo yes || echo no)"
log ""

# ---------------------------------------------------------------------------------------------------------------------
log "=== (a) node --check on every .js file, plus the unit tests"
mkdir -p "$T/pkg"; tar -xzf "$PKG" -C "$T/pkg"; P=$(ls -d "$T"/pkg/*/)
P=${P%/}
NODE="$P/runtime/node"
run "$NODE" --version
cnt=0; bad=0
while IFS= read -r f; do cnt=$((cnt+1)); "$NODE" --check "$f" 2>>"$T/check.err" || { bad=$((bad+1)); log "  syntax error: $f"; }; done \
  < <(find "$ROOT/server" "$P/server" -name '*.js' -not -path '*/node_modules/*' | sort)
log "node --check: $cnt files (repo server/ + packaged server/), $bad with errors"
(cd "$ROOT/server" && run "$NODE" test/unit.js); ut=$?
[ "$bad" = 0 ] && [ "$ut" = 0 ]; verdict a $?

# ---------------------------------------------------------------------------------------------------------------------
log "=== (b) fresh unpack, start through the desktop app, chat page served, listening on 127.0.0.1 only"
run ls -la "$P" "$P/runtime"
STRACE_LOG="$T/strace.log"
log "\$ WISP_DATA_DIR=$DATA WISP_PORT=$PORT OPENROUTER_API_KEY=<from key file, env only> strace -f -e trace=connect -o $STRACE_LOG $P/Wisp --background &"
env -i HOME="$HOME" PATH=/usr/bin:/bin USER="${USER:-user}" WISP_DATA_DIR="$DATA" WISP_PORT="$PORT" OPENROUTER_API_KEY="$KEY" \
  strace -f -qq -e trace=connect -o "$STRACE_LOG" "$P/Wisp" --background > "$T/client.out" 2>&1 &
SPID=$!
T0=$(date +%s)
ok=1
for i in $(seq 1 60); do
  [ -f "$DATA/local-pair.json" ] && curl -sf "http://127.0.0.1:$PORT/api/health" >/dev/null && break
  sleep 1
done
run cat "$T/client.out"
log "\$ cat $DATA/local-pair.json  (token masked)"
python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); d["token"]="<%d chars>"%len(d["token"]); d["login_url"]="<masked>"; print(json.dumps(d,indent=1))' "$DATA/local-pair.json" | tee -a "$REPORT" || ok=0
run stat -c '%a %n' "$DATA/local-pair.json" "$DATA" "$DATA/store.db"
[ "$(stat -c %a "$DATA/local-pair.json")" = 600 ] || ok=0
TOKEN=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["token"])' "$DATA/local-pair.json")
SRV_PID=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["pid"])' "$DATA/local-pair.json")
URL="http://127.0.0.1:$PORT"
log "\$ curl -s -o page.html -w '%{http_code} %{content_type}' $URL/"
code=$(curl -s -o "$T/page.html" -w '%{http_code} %{content_type}' "$URL/"); log "$code"
grep -o '<title>[^<]*</title>' "$T/page.html" | tee -a "$REPORT"
grep -q 'app.js' "$T/page.html" && [[ $code == 200* ]] || ok=0
log "\$ curl -s -o /dev/null -w '%{http_code}' -H 'Host: attacker.example' $URL/api/health   (DNS-rebinding guard)"
log "$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: attacker.example' "$URL/api/health")"
log "\$ curl -s -o /dev/null -w '%{http_code}' $URL/api/state   (no token)"
log "$(curl -s -o /dev/null -w '%{http_code}' "$URL/api/state")"
PIDS=$(ps -o pid= --ppid "$SPID"; pgrep -f "$P/Wisp" ; echo "$SRV_PID")
PIDS=$(echo $PIDS | tr ' ' '\n' | sort -u | tr '\n' ' ')
log "processes of this install: $PIDS"
run ps -o pid,ppid,args -p "$(echo $PIDS | tr ' ' ',')"
log "\$ ss -ltnup   (all listening sockets of those processes)"
ss -ltnup | awk 'NR==1' | tee -a "$REPORT"
LISTEN=$(ss -ltnup | grep -E "pid=($(echo $PIDS | tr ' ' '|' | sed 's/|$//'))," )
printf '%s\n' "$LISTEN" | tee -a "$REPORT"
nl=$(printf '%s\n' "$LISTEN" | grep -c . ); nonlocal=$(printf '%s\n' "$LISTEN" | awk '{print $5}' | grep -vcE '^(127\.0\.0\.1|\[::1\]):' )
log "listening sockets: $nl, not on loopback: $nonlocal"
[ "$nl" -ge 1 ] && [ "$nonlocal" = 0 ] || ok=0
verdict b $((1-ok))

api() { curl -s -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' "$@"; }
wait_turn() { # $1 chat id; waits until not running and an assistant answer exists
  for i in $(seq 1 180); do
    r=$(api "$URL/api/chats/$1/messages")
    if python3 -c 'import json,sys; d=json.loads(sys.argv[1]); m=d["messages"]; sys.exit(0 if not d["running"] and m and m[-1]["role"] in ("assistant","event") else 1)' "$r" 2>/dev/null; then echo "$r"; return 0; fi
    sleep 1
  done
  echo "$r"; return 1
}
show() { python3 -c '
import json,sys
for m in json.loads(sys.argv[1])["messages"]:
    t=(m.get("text") or "").replace("\n"," | ")
    extra=""
    if m.get("tool_calls"): extra=" calls="+json.dumps([[c["name"],c.get("args")] for c in m["tool_calls"]])[:400]
    if m["role"]=="tool": extra=" name="+str(m.get("name"))
    print("  [%s]%s %s" % (m["role"], extra, t[:400]))' "$1"; }

# ---------------------------------------------------------------------------------------------------------------------
log "=== (e, part 1) ${IDLE}s idle under strace (connect calls of the app and the server)"
sleep "$IDLE"
IDLE_END_LINE=$(wc -l < "$STRACE_LOG")
log "idle window done: $(( $(date +%s) - T0 ))s since start, strace lines so far: $IDLE_END_LINE"
log ""

# ---------------------------------------------------------------------------------------------------------------------
log "=== (c) one real chat turn through OpenRouter; the key lives only in the process environment"
log "\$ PUT /api/settings {engine: openrouter, model: $MODEL}"
api -X PUT "$URL/api/settings" -d "{\"engine\":\"openrouter\",\"model\":\"$MODEL\"}" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(json.dumps(d["settings"]))' | tee -a "$REPORT"
log "\$ GET /api/settings -> keys"
api "$URL/api/settings" | python3 -c 'import json,sys; print(json.dumps(json.load(sys.stdin)["keys"]))' | tee -a "$REPORT"
CHAT=$(api -X POST "$URL/api/chats" -d '{"title":"test c"}' | python3 -c 'import json,sys; print(json.load(sys.stdin)["chat"]["id"])')
log "\$ POST /api/chats/$CHAT/send {text: 'What is 17 times 23? Reply with the number only.'}"
api -X POST "$URL/api/chats/$CHAT/send" -d '{"text":"What is 17 times 23? Reply with the number only."}' | tee -a "$REPORT"; log ""
R=$(wait_turn "$CHAT"); show "$R" | tee -a "$REPORT"
ok=1
python3 -c 'import json,sys; m=json.loads(sys.argv[1])["messages"]; sys.exit(0 if any(x["role"]=="assistant" and "391" in (x.get("text") or "") for x in m) else 1)' "$R" || ok=0
log "\$ grep -rlF <key> $P $T   (package + temp dir incl. data, HOME and logs; prints file names only)"
if [ -n "$KEY" ]; then
  hits=$(grep -rlF -- "$KEY" "$P" "$T" 2>/dev/null | grep -v "^$STRACE_LOG$" ); log "files containing the key: ${hits:-none}"
  [ -z "$hits" ] || ok=0
  [ -f "$DATA/keys.json" ] && { log "keys.json exists (should not: key came from the environment)"; ok=0; } || log "keys.json: absent (key was never written)"
else log "no key file given"; ok=0; fi
verdict c $((1-ok))

# ---------------------------------------------------------------------------------------------------------------------
log "=== (d) the desktop app paired through local-pair.json; exec echo + a file listing through the pc tool"
log "\$ GET /api/devices"
api "$URL/api/devices" | python3 -c '
import json,sys
for d in json.load(sys.stdin)["devices"]:
    print("  ", {k:d.get(k) for k in ("id","name","kind","online","last_seen")}, "caps.os=%s" % (d.get("caps") or {}).get("os"))' | tee -a "$REPORT"
mkdir -p "$T/listme"; touch "$T/listme/alpha.txt" "$T/listme/beta.md"; mkdir "$T/listme/gamma"
api -X PUT "$URL/api/settings" -d '{"approvals":"ask"}' >/dev/null
CHAT=$(api -X POST "$URL/api/chats" -d '{"title":"test d"}' | python3 -c 'import json,sys; print(json.load(sys.stdin)["chat"]["id"])')
Q="Use the pc tool on my desktop device: first run the command: echo wisp-pc-ok-4711 ; then list the folder $T/listme with the ls op. Tell me what the command printed and the names in the folder."
log "\$ POST /api/chats/$CHAT/send {text: \"$Q\"}"
api -X POST "$URL/api/chats/$CHAT/send" -d "$(python3 -c 'import json,sys; print(json.dumps({"text":sys.argv[1]}))' "$Q")" | tee -a "$REPORT"; log ""
# approvals mode is "ask": approve each pc step the agent asks for, as the user would in the chat
for i in $(seq 1 150); do
  A=$(api "$URL/api/approvals")
  for id in $(python3 -c 'import json,sys; [print(a["id"]) for a in json.loads(sys.argv[1]).get("approvals",[])]' "$A"); do
    log "approval asked: $(python3 -c 'import json,sys; a=[x for x in json.loads(sys.argv[1])["approvals"] if x["id"]==sys.argv[2]][0]; print(a.get("tool"), str(a.get("summary"))[:200])' "$A" "$id") -> allow"
    api -X POST "$URL/api/approvals/$id" -d '{"allow":true}' >/dev/null
  done
  r=$(api "$URL/api/chats/$CHAT/messages")
  python3 -c 'import json,sys; d=json.loads(sys.argv[1]); m=d["messages"]; sys.exit(0 if not d["running"] and m and m[-1]["role"] in ("assistant","event") else 1)' "$r" 2>/dev/null && break
  sleep 1
done
show "$r" | tee -a "$REPORT"
ok=1
python3 - "$r" <<'EOF' | tee -a "$REPORT" || ok=0
import json,sys
m=json.loads(sys.argv[1])["messages"]
tools=[x for x in m if x["role"]=="tool" and x.get("name")=="pc"]
ex=any("wisp-pc-ok-4711" in (x.get("text") or "") for x in tools)
ls=any("alpha.txt" in (x.get("text") or "") and "beta.md" in (x.get("text") or "") for x in tools)
print("pc tool results: %d; exec echo came back: %s; ls listed the files: %s" % (len(tools), ex, ls))
sys.exit(0 if ex and ls else 1)
EOF
verdict d $((1-ok))

# ---------------------------------------------------------------------------------------------------------------------
log "=== (e, part 2) every connect() during the run (idle + turns), app and server"
log "\$ $P/Wisp stop"
env -i HOME="$HOME" PATH=/usr/bin:/bin WISP_DATA_DIR="$DATA" WISP_PORT="$PORT" "$P/Wisp" stop 2>&1 | tee -a "$REPORT"
for i in $(seq 1 20); do kill -0 "$SPID" 2>/dev/null || break; sleep 1; done
kill -0 "$SPID" 2>/dev/null && { log "app still running after stop"; kill "$SPID"; }
python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print("local-pair.json after stop: pid=%s stopped=%s" % (d.get("pid"), d.get("stopped")))' "$DATA/local-pair.json" | tee -a "$REPORT"
log "run length: $(( $(date +%s) - T0 ))s; strace lines: $(wc -l < "$STRACE_LOG")"
PROVIDER_IPS=$(getent ahosts openrouter.ai | awk '{print $1}' | sort -u | tr '\n' ' ')
RESOLVERS=$(awk '/^nameserver/{print $2}' /etc/resolv.conf | tr '\n' ' ')
log "openrouter.ai resolves to: $PROVIDER_IPS"
log "DNS resolvers (/etc/resolv.conf): $RESOLVERS"
log "notes: port-0 connects are glibc getaddrinfo() sorting the provider's addresses (RFC 6724): a UDP socket is connected"
log "       to learn the source address, no packet is sent. 127.0.0.1:11434, :1234 and :8080 are the app looking for a local model"
log "       server (Ollama / LM Studio / llama.cpp) on this machine. nscd is the local name-service cache."
python3 - "$STRACE_LOG" "$IDLE_END_LINE" "$PORT" "$PROVIDER_IPS" "$RESOLVERS" <<'EOF' | tee -a "$REPORT"; netok=${PIPESTATUS[0]}
import re,sys,collections
logf, idle_end, port, prov, resolvers = sys.argv[1], int(sys.argv[2]), sys.argv[3], set(sys.argv[4].split()), set(sys.argv[5].split())
rows=collections.Counter(); bad=[]
for n,line in enumerate(open(logf),1):
    if 'connect(' not in line: continue
    phase='idle' if n<=idle_end else 'turns'
    m=re.search(r'sa_family=AF_INET6?,\s*sin6?_port=htons\((\d+)\),.*?(?:inet_addr\("([^"]+)"\)|inet_pton\(AF_INET6,\s*"([^"]+)")',line)
    if m:
        p,a=m.group(1),m.group(2) or m.group(3)
        a=a.replace('::ffff:','')
        if a.startswith('127.') or a=='::1': kind='loopback'
        elif a in prov and p=='443': kind='provider (openrouter.ai)'
        elif a in prov and p=='0': kind='provider address, port 0 (getaddrinfo sort probe, no packet)'
        elif a in resolvers and p=='53': kind='DNS resolver'
        else: kind='OTHER'; bad.append(line.strip())
        rows[(phase,kind,'%s:%s'%(a,p))]+=1
        continue
    m=re.search(r'sa_family=AF_UNIX,\s*sun_path=(@?"[^"]*")',line)
    if m:
        rows[(phase,'unix socket',m.group(1))]+=1; continue
    if 'AF_UNSPEC' in line: rows[(phase,'AF_UNSPEC (address-family probe, no traffic)','-')]+=1; continue
    rows[(phase,'OTHER',line.strip()[:120])]+=1; bad.append(line.strip())
print("%-6s %-62s %-28s %s" % ("phase","kind","address","count"))
for (ph,k,a),c in sorted(rows.items()): print("%-6s %-62s %-28s %d" % (ph,k,a,c))
print("connections to anything other than loopback, the DNS resolver and openrouter.ai:443: %d" % len(bad))
for b in bad[:20]: print("  ", b)
sys.exit(1 if bad else 0)
EOF
verdict e "$netok"

log "=== summary: $FAILS failed"
rm -rf "$T"
exit "$FAILS"
