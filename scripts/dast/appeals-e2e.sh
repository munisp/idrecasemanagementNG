#!/usr/bin/env bash
# Author: Patrick Munis at newwave
# appeals-e2e.sh — live end-to-end verification of the appeals pipeline:
#
#   IMAP mailbox (pymap) -> appeals-py worker -> case-api intake (message_id
#   dedup, case auto-link, language heuristic) -> storage gateway (attachment
#   bytes) -> packet collect -> CEZE upload (fixture receiver) -> receipt,
#   notifications, outbox events. Then a redelivery pass proves the UID
#   cursor + message_id dedup prevent duplicates.
#
# Prereqs: the DAST stack is already up (postgres with migrations applied,
# case-api, storage-rs, JWKS harness, temporal stub — scripts/dast/start-stack.sh),
# and `pip install pymap` (the IMAP fixture; stdlib-only everything else).
#
# Usage:  BASE=http://127.0.0.1:8080 \
#         PSQL="psql -h 127.0.0.1 -U idre -d idre" \
#         bash scripts/dast/appeals-e2e.sh
set -u
cd "$(dirname "$0")"

BASE="${BASE:-http://127.0.0.1:8080}"
PSQL="${PSQL:-psql -h 127.0.0.1 -U idre -d idre}"
WORKER_TOKEN="${WORKER_TOKEN:-dev-worker-token}"
STORAGE_GATEWAY_URL="${STORAGE_GATEWAY_URL:-http://127.0.0.1:8094}"
STORAGE_INTERNAL_TOKEN="${STORAGE_INTERNAL_TOKEN:-dev-storage-token}"
TENANT="${TENANT:-tx}"
IMAP_PORT="${IMAP_PORT:-1143}"
CEZE_PORT="${CEZE_PORT:-8099}"
WORK="${WORK:-$(mktemp -d /tmp/appeals-e2e.XXXXXX)}"
mkdir -p "$WORK/state" "$WORK/ceze"

PASS=0; FAIL=0
chk() { # chk "desc" want got
  if [ "$2" = "$3" ]; then PASS=$((PASS+1)); echo "PASS  $1 ($3)";
  else FAIL=$((FAIL+1)); echo "FAIL  $1 (want $2, got $3)"; fi
}

python3 -c "import pymap" 2>/dev/null || pip install -q pymap || {
  echo "pymap unavailable — cannot run the IMAP fixture"; exit 1; }

# Tenant appeals config pointed at the fixture CEZE receiver.
# The case number must match the platform pattern ([A-Z]{2,}-YYYY-NNN+) —
# the worker's auto-link regex intentionally rejects non-conforming text.
CASE_NUM="$(echo "$TENANT" | tr '[:lower:]' '[:upper:]')-2026-000001"
$PSQL -q -v ON_ERROR_STOP=1 <<SQL
UPDATE public.program_rules
SET config = config || jsonb_build_object('appeals', jsonb_build_object(
  'attorney_email', 'attorney.e2e@example.org',
  'attorney_sub',   'tx-attorney-1',
  'pm_emails',      jsonb_build_array('pm.e2e@example.org'),
  'notify_hours',   24, 'collect_hours', 72, 'upload_hours', 120,
  'ceze_endpoint',  'http://127.0.0.1:${CEZE_PORT}/ceze/packets',
  'languages',      jsonb_build_array('en','es')))
WHERE tenant = '${TENANT}';
INSERT INTO tenant_${TENANT}.cases (case_number, status)
VALUES ('${CASE_NUM}', 'OPEN') ON CONFLICT (case_number) DO NOTHING;
SQL

# Fixtures: IMAP mailbox with one appeal (attachment + case number in the
# subject) and the CEZE receiver.
nohup pymap --host 127.0.0.1 --port "$IMAP_PORT" --no-tls dict \
  --demo-user appeals --demo-password appealspass >"$WORK/pymap.log" 2>&1 &
PYMAP_PID=$!
nohup env CEZE_PORT="$CEZE_PORT" CEZE_STORE="$WORK/ceze" python3 ceze-receiver.py >"$WORK/ceze.log" 2>&1 &
CEZE_PID=$!
trap 'kill $PYMAP_PID $CEZE_PID 2>/dev/null' EXIT
sleep 2

E2E_RUN=$(date +%s)
python3 - "$IMAP_PORT" "$E2E_RUN" "$CASE_NUM" <<'PYEOF'
import imaplib, sys
from email.message import EmailMessage
port, run, case_num = int(sys.argv[1]), sys.argv[2], sys.argv[3]
msg = EmailMessage()
msg["Message-ID"] = f"<e2e-appeal-{run}@example.org>"
msg["From"] = "claimant.counsel@example.org"
msg["To"] = "appeals@idre.example.org"
msg["Subject"] = f"Appeal of adverse determination - case {case_num}"
msg.set_content(f"We appeal the adverse determination for case {case_num}. "
                "Supporting medical records attached.")
msg.add_attachment(b"%PDF-1.4\n%e2e exhibit\n" + bytes(range(256)) + b"\n%%EOF\n",
                   maintype="application", subtype="pdf", filename="exhibit-a.pdf")
m = imaplib.IMAP4("127.0.0.1", port)
m.login("appeals", "appealspass")
typ, _ = m.append("INBOX", None, None, msg.as_bytes())
assert typ == "OK", "IMAP APPEND failed"
m.logout()
print("mailbox seeded")
PYEOF

# One worker cycle is enough: intake -> collect -> upload.
env CASE_API_URL="$BASE" WORKER_TOKEN="$WORKER_TOKEN" TENANTS="$TENANT" \
  APPEALS_IMAP_HOST=127.0.0.1 APPEALS_IMAP_PORT="$IMAP_PORT" \
  APPEALS_IMAP_USER=appeals APPEALS_IMAP_PASS=appealspass APPEALS_IMAP_SSL=0 \
  STORAGE_GATEWAY_URL="$STORAGE_GATEWAY_URL" \
  STORAGE_INTERNAL_TOKEN="$STORAGE_INTERNAL_TOKEN" OPENDAL_BUCKET=e2e \
  POLL_SECONDS=2 STATE_DIR="$WORK/state" CEZE_TOKEN= \
  timeout 20 python3 ../../services/appeals-py/worker.py >"$WORK/worker.log" 2>&1 || true
cat "$WORK/worker.log"

MSGID="<e2e-appeal-${E2E_RUN}@example.org>"
ROW=$($PSQL -q -t -A -F'|' -c \
  "SELECT status, language, case_id IS NOT NULL, assigned_attorney, ceze_receipt
   FROM tenant_${TENANT}.appeals WHERE message_id='${MSGID}'")
chk "appeal recorded from mailbox (status UPLOADED_FOR_REVIEW)" \
    "UPLOADED_FOR_REVIEW" "$(echo "$ROW" | cut -d'|' -f1)"
chk "language heuristic (en)" "en" "$(echo "$ROW" | cut -d'|' -f2)"
chk "auto-linked to case ${CASE_NUM}" "t" "$(echo "$ROW" | cut -d'|' -f3)"
chk "attorney assigned from program config" "tx-attorney-1" "$(echo "$ROW" | cut -d'|' -f4)"
case "$(echo "$ROW" | cut -d'|' -f5)" in CZ-*) chk "CEZE receipt recorded" ok ok;; *) chk "CEZE receipt recorded" ok missing;; esac
chk "attachment row recorded with hash" "exhibit-a.pdf|t" "$($PSQL -q -t -A -F'|' -c \
  "SELECT filename, sha256 IS NOT NULL FROM tenant_${TENANT}.appeal_documents d
   JOIN tenant_${TENANT}.appeals a ON a.id=d.appeal_id WHERE a.message_id='${MSGID}'")"
grep -aq "%PDF-1.4" "$WORK"/ceze/packet-*.bin 2>/dev/null \
  && chk "CEZE packet carries the attachment bytes" ok ok || chk "CEZE packet carries the attachment bytes" ok missing
chk "attorney notified (bell)" "t" "$($PSQL -q -t -A -c \
  "SELECT EXISTS (SELECT 1 FROM public.notifications WHERE tenant='${TENANT}' AND user_sub='tx-attorney-1' AND type='ASSIGNMENT')")"
chk "outbox event on idre.${TENANT}.appeals" "t" "$($PSQL -q -t -A -c \
  "SELECT EXISTS (SELECT 1 FROM tenant_${TENANT}.outbox WHERE topic='idre.${TENANT}.appeals')")"

# Redelivery pass: same mailbox, cursor + message_id dedup must not duplicate.
env CASE_API_URL="$BASE" WORKER_TOKEN="$WORKER_TOKEN" TENANTS="$TENANT" \
  APPEALS_IMAP_HOST=127.0.0.1 APPEALS_IMAP_PORT="$IMAP_PORT" \
  APPEALS_IMAP_USER=appeals APPEALS_IMAP_PASS=appealspass APPEALS_IMAP_SSL=0 \
  STORAGE_GATEWAY_URL="$STORAGE_GATEWAY_URL" \
  STORAGE_INTERNAL_TOKEN="$STORAGE_INTERNAL_TOKEN" OPENDAL_BUCKET=e2e \
  POLL_SECONDS=2 STATE_DIR="$WORK/state" CEZE_TOKEN= \
  timeout 12 python3 ../../services/appeals-py/worker.py >>"$WORK/worker.log" 2>&1 || true
chk "mailbox redelivery does not duplicate" "1" "$($PSQL -q -t -A -c \
  "SELECT count(*) FROM tenant_${TENANT}.appeals WHERE message_id='${MSGID}'")"

echo
echo "appeals-e2e: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
