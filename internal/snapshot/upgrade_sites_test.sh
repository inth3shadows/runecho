#!/usr/bin/env bash
# Compile consumers against a future schema without adding a production test switch.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export RUNECHO_HOME="$tmp"
go build -o "$tmp/ir" ./cmd/runecho-ir
"$tmp/ir" repo list
python3 - "$tmp" <<'PY'
import json, pathlib, sqlite3, sys
home = pathlib.Path(sys.argv[1])
with sqlite3.connect(home/'history.db') as db:
    db.execute("insert into snapshots(session_id,label,timestamp,root,root_hash) values('','','','','')")
    db.execute("insert into files(snapshot_id,path,content_hash) values(1,'a.go','abc')")
(home/'overlay.json').write_text(json.dumps({'Replace':{str(pathlib.Path('internal/snapshot/future.go').resolve()):str(home/'future.go')}}))
PY
cat > "$tmp/future.go" <<'GO'
package snapshot
import "database/sql"
func init(){
 migrations=append(migrations,func(*sql.Tx)error{return nil})
 SchemaVersion=len(migrations)
 heavy[SchemaVersion]=true
}
GO
go build -overlay "$tmp/overlay.json" -o "$tmp/" ./cmd/runecho-{guard,ir,mcp}
ir="$tmp/runecho-ir"
guard="$tmp/runecho-guard"
pending() {
 if "$@" >"$tmp/output" 2>&1; then exit 1; fi
 grep -q 'runecho-ir store upgrade' "$tmp/output"
}
mkdir "$tmp/tree"
echo 'package demo' > "$tmp/tree/a.go"
"$ir" "$tmp/tree"
test -f "$tmp/tree/.ai/ir.json"
pending "$ir" repo list
rm -f "$tmp/history.db.checked"
pending "$ir" repo list
pending "$tmp/runecho-mcp"
python3 - "$tmp/history.db.upgrade.json" <<'PY'
import datetime, json, sys
with open(sys.argv[1], 'w') as f:
    json.dump(dict(status='failed', error='step failed', at=datetime.datetime.now(datetime.timezone.utc).isoformat()), f)
PY
pending "$ir" repo reindex --all
grep -q 'waiting.*step failed' "$tmp/output"

"$ir" backup "$tmp/copy.db"
"$ir" doctor >"$tmp/report" 2>&1 || true
grep -q "step failed" "$tmp/report"
test "$(grep -c 'runecho-ir store upgrade' "$tmp/report")" = 1
if grep -q 'not enrolled' "$tmp/report"; then exit 1; fi
"$guard" 2>&1 | grep -q 'runecho-ir store upgrade'
pending env RUNECHO_GUARD_STRICT=1 "$guard"
hook() {
 echo "{\"tool_name\":\"Write\",\"session_id\":\"test\",\"tool_input\":{\"file_path\":\"$tmp/a.$1\",\"content\":\"hello()\"}}" |
 RUNECHO_GUARD_CONTRACT=1 "$guard" --hook-mode | grep -q 'runecho-ir store upgrade'
 tail -1 "$tmp/decisions.jsonl" | grep -q 'upgrade-pending'
}
hook go
hook md
echo "{\"protocol\":1,\"path\":\"$tmp/a.go\",\"content\":\"hello()\"}" |
 "$guard" --protocol | grep -q 'upgrade-pending'
echo "{\"protocol\":1,\"path\":\"$tmp/a.py\",\"content\":\"def f(a): return a\\nf(typo=1)\"}" |
 RUNECHO_GUARD_CALLSHAPE=1 "$guard" --protocol >"$tmp/python.json"
python3 - "$tmp/python.json" <<'PY'
import json, sys
with open(sys.argv[1]) as f:
    checks = {r['check']: r for r in json.load(f)['results']}
assert checks['call-shape']['verdict'] == 'violation', checks
PY
export RUNECHO_DEBUG=1
echo "{\"tool_name\":\"Write\",\"tool_input\":{\"file_path\":\"$tmp/tree/a.go\"}}" | "$guard" --outcome-mode
tail -1 "$tmp/decisions.jsonl" | grep -q 'upgrade-pending'
"$guard" --build-index "$tmp/tree" test
tail -1 "$tmp/decisions.jsonl" | grep -q 'build-upgrade-pending'

"$ir" store upgrade | grep -q 'No repos enrolled'
"$ir" store upgrade >"$tmp/output"
grep -qi 'nothing pending' "$tmp/output"
grep -q '"status":"success"' "$tmp/history.db.upgrade.json"
python3 -c 'import os, sys; os.utime(sys.argv[1], (1, 1))' "$tmp"/backups/pre-v10-*.db
"$ir" doctor >"$tmp/report" 2>&1 || true
grep -q 'pre-v10-.*bytes' "$tmp/report"
test -s "$tmp"/backups/pre-v10-*.db
cp "$tmp/copy.db" "$tmp/history.db"

"$ir" repo reindex --all | grep -q 'No repos enrolled'
python3 - "$tmp" <<'PY'
import sqlite3, sys
for name, version in [('copy.db',9),('history.db',10)]:
    with sqlite3.connect(sys.argv[1]+'/'+name) as db:
        assert db.execute('pragma user_version').fetchone() == (version,)
PY
