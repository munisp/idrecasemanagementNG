# Author: Patrick Munis at newwave
"""Appeals worker: Appeals mailbox -> case-api -> review packet -> CEZE.

Implements the four workflow steps for appeal management:

  1. RECEIVE   poll the Appeals IMAP mailbox (UID cursor + Message-ID dedup
               server-side), parse the notice, store attachments through the
               storage gateway, and record the appeal via
               POST /internal/appeals/intake.
  2. (case-api notifies the assigned attorney + program manager on intake.)
  3. COLLECT   assemble the review packet (notice text + every attachment),
               then POST /internal/appeals/{id}/collected.
  4. UPLOAD    push the packet to the tenant's CEZE endpoint and record the
               receipt via POST /internal/appeals/{id}/uploaded.

Plus a deadline sweep: POST /internal/appeals/escalations/run each cycle so
breached notification/collection/upload deadlines escalate to the PM.

Stdlib only (imaplib/email/urllib/hashlib) — no vendor SDKs. All platform
access is through case-api's worker-token endpoints and the storage gateway's
X-Internal-Auth; the worker holds no database credentials.

Config (env):
  CASE_API_URL            e.g. http://case-api:8080
  WORKER_TOKEN            shared worker secret (Bearer)
  TENANTS                 comma-separated tenant ids to poll (e.g. "tx,fl")
  APPEALS_IMAP_HOST/PORT  Appeals mailbox server (empty host disables intake)
  APPEALS_IMAP_USER/PASS  mailbox credentials
  APPEALS_IMAP_MAILBOX    folder, default INBOX
  APPEALS_IMAP_SSL        "1" (default) for IMAPS, "0" for STARTTLS-less plain
  STORAGE_GATEWAY_URL     storage-rs gateway (objects API)
  STORAGE_INTERNAL_TOKEN  gateway X-Internal-Auth token
  OPENDAL_BUCKET          object bucket, default "idre"
  CEZE_TOKEN              bearer token for the CEZE endpoint (if it wants one)
  POLL_SECONDS            loop interval, default 60
  STATE_DIR               cursor directory, default /tmp/appeals-state
"""

from __future__ import annotations

import email
import email.policy
import email.utils
import hashlib
import imaplib
import io
import json
import os
import re
import tempfile
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone

CASE_API = os.environ.get("CASE_API_URL", "http://localhost:8080").rstrip("/")
WORKER_TOKEN = os.environ.get("WORKER_TOKEN", "")
TENANTS = [t.strip() for t in os.environ.get("TENANTS", "").split(",") if t.strip()]
IMAP_HOST = os.environ.get("APPEALS_IMAP_HOST", "")
IMAP_PORT = int(os.environ.get("APPEALS_IMAP_PORT", "993"))
IMAP_USER = os.environ.get("APPEALS_IMAP_USER", "")
IMAP_PASS = os.environ.get("APPEALS_IMAP_PASS", "")
IMAP_MAILBOX = os.environ.get("APPEALS_IMAP_MAILBOX", "INBOX")
IMAP_SSL = os.environ.get("APPEALS_IMAP_SSL", "1") != "0"
GATEWAY = os.environ.get("STORAGE_GATEWAY_URL", "").rstrip("/")
GATEWAY_TOKEN = os.environ.get("STORAGE_INTERNAL_TOKEN", "")
BUCKET = os.environ.get("OPENDAL_BUCKET", "idre")
CEZE_TOKEN = os.environ.get("CEZE_TOKEN", "")
POLL_SECONDS = int(os.environ.get("POLL_SECONDS", "60"))
# Cursor dir: compose mounts a named volume at /state; outside compose the
# stdlib tempdir is fine — the file holds only an IMAP UID integer, and a lost
# cursor just re-offers mail the API then dedups on message_id.
STATE_DIR = os.environ.get("STATE_DIR", "") or os.path.join(tempfile.gettempdir(), "appeals-state")

# Case-number reference inside a notice subject/body, e.g. "TX-2026-001234".
CASE_RE = re.compile(r"\b([A-Z]{2,}-\d{4}-\d{3,})\b")

EN_STOP = {"the", "a", "an", "of", "to", "and", "is", "for", "on", "your", "case", "appeal", "we", "you"}
ES_STOP = {"el", "la", "de", "que", "en", "y", "su", "caso", "apelación", "para", "los", "las", "una", "usted"}


def log(msg: str) -> None:
    print(f"[appeals-worker {datetime.now(timezone.utc).isoformat()}] {msg}", flush=True)


def api(method: str, tenant: str, path: str, payload: dict | None = None) -> dict:
    """case-api worker-token call; returns parsed JSON or raises."""
    body = json.dumps(payload).encode() if payload is not None else None
    req = urllib.request.Request(
        f"{CASE_API}/v1/tenants/{tenant}{path}", data=body, method=method)
    req.add_header("Authorization", f"Bearer {WORKER_TOKEN}")
    req.add_header("Content-Type", "application/json")
    with urllib.request.urlopen(req, timeout=60) as resp:  # nosec B310  # internal case-api address from service config
        return json.loads(resp.read() or b"{}")


def tenant_config(tenant: str) -> dict:
    try:
        return api("GET", tenant, "/internal/appeals/config")
    except Exception as e:  # config may be absent; defaults still apply
        log(f"{tenant}: config fetch failed ({e}); using defaults")
        return {}


def detect_language(text: str, configured: list[str]) -> str:
    """Stopword-count heuristic over the tenant's configured languages."""
    words = re.findall(r"[a-záéíóúñü]+", text.lower())
    en = sum(1 for w in words if w in EN_STOP)
    es = sum(1 for w in words if w in ES_STOP)
    guess = "es" if es > en else "en"
    return guess if not configured or guess in configured else configured[0]


def put_object(key: str, data: bytes, content_type: str) -> None:
    req = urllib.request.Request(
        f"{GATEWAY}/objects/{BUCKET}/{key}", data=data, method="PUT")
    req.add_header("X-Internal-Auth", GATEWAY_TOKEN)
    req.add_header("Content-Type", content_type or "application/octet-stream")
    with urllib.request.urlopen(req, timeout=300):  # nosec B310  # internal storage-gateway address from service config
        return None


def get_object(key: str) -> bytes:
    req = urllib.request.Request(f"{GATEWAY}/objects/{BUCKET}/{key}", method="GET")
    req.add_header("X-Internal-Auth", GATEWAY_TOKEN)
    with urllib.request.urlopen(req, timeout=300) as resp:  # nosec B310  # internal storage-gateway address from service config
        return resp.read()


def cursor_path(tenant: str) -> str:
    os.makedirs(STATE_DIR, exist_ok=True)
    return os.path.join(STATE_DIR, f"uid-{tenant}.txt")


def load_cursor(tenant: str) -> int:
    try:
        with open(cursor_path(tenant)) as f:
            return int(f.read().strip() or "0")
    except (OSError, ValueError):
        return 0


def save_cursor(tenant: str, uid: int) -> None:
    tmp = cursor_path(tenant) + ".tmp"
    with open(tmp, "w") as f:
        f.write(str(uid))
    os.replace(tmp, cursor_path(tenant))


def message_text(msg) -> str:
    """text/plain body, falling back to stripped text/html."""
    plain, html = "", ""
    for part in msg.walk():
        ctype = part.get_content_type()
        if part.get_content_disposition() == "attachment":
            continue
        try:
            payload = part.get_payload(decode=True) or b""
            text = payload.decode(part.get_content_charset() or "utf-8", errors="replace")
        except Exception:
            continue
        if ctype == "text/plain" and not plain:
            plain = text
        elif ctype == "text/html" and not html:
            html = text
    if plain:
        return plain
    return re.sub(r"<[^>]+>", " ", html)


def poll_mailbox(tenant: str, cfg: dict) -> None:
    """Step 1: pull new Appeals mailbox messages and record them."""
    if not IMAP_HOST:
        return
    last_uid = load_cursor(tenant)
    conn = imaplib.IMAP4_SSL(IMAP_HOST, IMAP_PORT) if IMAP_SSL else imaplib.IMAP4(IMAP_HOST, IMAP_PORT)
    try:
        if IMAP_USER:
            conn.login(IMAP_USER, IMAP_PASS)
        conn.select(IMAP_MAILBOX, readonly=True)
        # UID search: everything after the cursor. Redelivery is safe — the
        # API dedups on message_id.
        start = last_uid + 1 if last_uid else 1
        typ, data = conn.uid("SEARCH", None, f"UID {start}:*")
        if typ != "OK" or not data or not data[0]:
            return
        uids = [int(u) for u in data[0].split()]
        if last_uid and not uids:  # empty window
            return
        for uid in uids:
            if uid <= last_uid:
                continue
            typ, fetched = conn.uid("FETCH", str(uid), "(RFC822)")
            if typ != "OK" or not fetched or not isinstance(fetched[0], tuple):
                continue
            msg = email.message_from_bytes(fetched[0][1], policy=email.policy.default)
            subject = str(msg.get("Subject", ""))
            from_addr = email.utils.parseaddr(str(msg.get("From", "")))[1]
            date_hdr = str(msg.get("Date", ""))
            try:
                received = email.utils.parsedate_to_datetime(date_hdr).astimezone(timezone.utc)
            except Exception:
                received = datetime.now(timezone.utc)
            msg_id = str(msg.get("Message-ID", "")).strip()
            if not msg_id:
                # Synthesized id so a cursor loss still can't duplicate.
                msg_id = "sha256:" + hashlib.sha256(
                    f"{from_addr}|{subject}|{date_hdr}".encode()).hexdigest()
            body = message_text(msg)
            case_m = CASE_RE.search(subject + "\n" + body)

            attachments = []
            prefix = hashlib.sha256(msg_id.encode()).hexdigest()[:24]
            for part in msg.walk():
                if part.get_content_disposition() != "attachment":
                    continue
                fname = part.get_filename() or "attachment.bin"
                data_b = part.get_payload(decode=True) or b""
                sha = hashlib.sha256(data_b).hexdigest()
                key = f"appeals/{tenant}/{prefix}/{fname}"
                put_object(key, data_b, part.get_content_type())
                attachments.append({
                    "object_key": key, "filename": fname,
                    "content_type": part.get_content_type(),
                    "size_bytes": len(data_b), "sha256": sha, "sealed": False,
                })

            res = api("POST", tenant, "/internal/appeals/intake", {
                "case_number": case_m.group(1) if case_m else "",
                "message_id": msg_id, "from": from_addr, "subject": subject,
                "body": body, "received_at": received.isoformat(),
                "language": detect_language(subject + " " + body, cfg.get("languages") or []),
                "attachments": attachments,
            })
            log(f"{tenant}: intake uid={uid} -> {res.get('appeal_number')} "
                f"(created={res.get('created')}, attachments={len(attachments)})")
            save_cursor(tenant, uid)
    finally:
        try:
            conn.logout()
        except Exception:
            pass


def process_pending(tenant: str, cfg: dict) -> None:
    """Steps 3+4: build the packet, then upload it to CEZE."""
    try:
        pending = api("GET", tenant, "/internal/appeals/pending").get("appeals", [])
    except Exception as e:
        log(f"{tenant}: pending fetch failed: {e}")
        return
    ceze = (cfg.get("ceze_endpoint") or "").strip()
    for ap in pending:
        aid, num, status = ap["id"], ap["appeal_number"], ap["status"]
        try:
            if status == "ATTORNEY_NOTIFIED":
                # Step 3: the packet is the stored notice + attachments; the
                # API recorded both at intake. Nothing to move — mark ready.
                api("POST", tenant, f"/internal/appeals/{aid}/collected", {})
                log(f"{tenant}: {num} packet collected "
                    f"({len(ap.get('documents', []))} documents)")
                status = "DOCS_COLLECTED"
            if status == "DOCS_COLLECTED":
                if not ceze:
                    continue  # no review system configured for this tenant
                receipt = upload_to_ceze(tenant, ap, ceze)
                api("POST", tenant, f"/internal/appeals/{aid}/uploaded",
                    {"ceze_receipt": receipt})
                log(f"{tenant}: {num} uploaded to CEZE (receipt {receipt})")
        except urllib.error.HTTPError as e:
            log(f"{tenant}: {num} step failed: HTTP {e.code} {e.read()[:200]!r}")
        except Exception as e:
            log(f"{tenant}: {num} step failed: {e}")


def upload_to_ceze(tenant: str, ap: dict, endpoint: str) -> str:
    """Multipart POST of the whole packet to CEZE; returns the receipt id."""
    boundary = "----appeals" + hashlib.sha256(ap["id"].encode()).hexdigest()[:16]
    buf = io.BytesIO()

    def field(name: str, value: str) -> None:
        buf.write(f"--{boundary}\r\nContent-Disposition: form-data; "
                  f'name="{name}"\r\n\r\n{value}\r\n'.encode())

    def filefield(name: str, filename: str, ctype: str, data: bytes) -> None:
        buf.write(f"--{boundary}\r\nContent-Disposition: form-data; "
                  f'name="{name}"; filename="{filename}"\r\n'
                  f"Content-Type: {ctype}\r\n\r\n".encode())
        buf.write(data)
        buf.write(b"\r\n")

    field("tenant", tenant)
    field("appeal_number", ap["appeal_number"])
    field("appeal_id", ap["id"])
    field("case_id", ap.get("case_id") or "")
    field("language", ap.get("language") or "en")
    count = 0
    for doc in ap.get("documents", []):
        data = get_object(doc["object_key"])
        filefield("files", doc.get("filename") or f"doc-{count}.bin",
                  "application/octet-stream", data)
        count += 1
    buf.write(f"--{boundary}--\r\n".encode())

    req = urllib.request.Request(endpoint, data=buf.getvalue(), method="POST")
    req.add_header("Content-Type", f"multipart/form-data; boundary={boundary}")
    if CEZE_TOKEN:
        req.add_header("Authorization", f"Bearer {CEZE_TOKEN}")
    with urllib.request.urlopen(req, timeout=300) as resp:  # nosec B310  # per-tenant review-system endpoint from program config
        body = resp.read()[:4096].decode("utf-8", errors="replace")
        try:
            parsed = json.loads(body)
            return str(parsed.get("receipt") or parsed.get("id") or body[:200])
        except ValueError:
            return body[:200] or f"HTTP {resp.status}"


def main() -> None:
    if not TENANTS:
        log("TENANTS is empty — nothing to do; set TENANTS=tx,fl,...")
    log(f"starting: tenants={TENANTS} mailbox={IMAP_HOST or '(disabled)'} "
        f"poll={POLL_SECONDS}s")
    while True:
        for tenant in TENANTS:
            cfg = tenant_config(tenant)
            try:
                poll_mailbox(tenant, cfg)
            except Exception as e:
                log(f"{tenant}: mailbox poll failed: {e}")
            process_pending(tenant, cfg)
            try:
                res = api("POST", tenant, "/internal/appeals/escalations/run", {})
                if res.get("escalated"):
                    log(f"{tenant}: escalated {res['escalated']} deadline breach(es)")
            except Exception as e:
                log(f"{tenant}: escalation sweep failed: {e}")
        time.sleep(POLL_SECONDS)


if __name__ == "__main__":
    main()
