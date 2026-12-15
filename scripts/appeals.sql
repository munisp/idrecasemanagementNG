-- Author: Patrick Munis at newwave
-- Appeal management (2026-12-16): per-tenant appeals received from the
-- Appeals mailbox, attorney/PM-only workflow RECEIVED -> ATTORNEY_NOTIFIED ->
-- DOCS_COLLECTED -> UPLOADED_FOR_REVIEW -> IN_REVIEW -> CLOSED_*, with
-- document links and an append-only event audit. Mailbox redelivery is
-- deduped on message_id (partial unique index below).
--
-- Access is enforced in the API (ATTORNEY + PM only); the tables themselves
-- carry no role logic.

DO $$
DECLARE sch text;
BEGIN
    FOR sch IN SELECT schema_name FROM information_schema.schemata
               WHERE schema_name LIKE 'tenant\_%' LOOP
        EXECUTE format($ddl$
            CREATE TABLE IF NOT EXISTS %I.appeals (
                id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
                appeal_number   text NOT NULL,
                case_id         uuid,                 -- NULL until attorney triage links a case
                status          text NOT NULL DEFAULT 'RECEIVED',
                source          text NOT NULL,        -- EMAIL | MANUAL
                message_id      text,                 -- RFC822 Message-ID (EMAIL source; dedup key)
                from_addr       text,
                subject         text,
                body            text,
                language        text NOT NULL DEFAULT 'en',
                assigned_attorney text,               -- keycloak sub
                received_at     timestamptz NOT NULL DEFAULT now(),
                attorney_notified_at timestamptz,
                docs_collected_at    timestamptz,
                uploaded_at          timestamptz,
                review_started_at    timestamptz,
                closed_at            timestamptz,
                ceze_receipt    text,                 -- review-system confirmation reference
                details         jsonb NOT NULL DEFAULT '{}',
                created_at      timestamptz NOT NULL DEFAULT now(),
                updated_at      timestamptz NOT NULL DEFAULT now()
            );
            -- Newest notice first is the default listing order.
            CREATE INDEX IF NOT EXISTS appeals_received ON %I.appeals (received_at DESC, id);
            CREATE INDEX IF NOT EXISTS appeals_status   ON %I.appeals (status, received_at DESC);
            CREATE INDEX IF NOT EXISTS appeals_case     ON %I.appeals (case_id) WHERE case_id IS NOT NULL;
            CREATE UNIQUE INDEX IF NOT EXISTS appeals_number ON %I.appeals (appeal_number);
            CREATE UNIQUE INDEX IF NOT EXISTS appeals_message ON %I.appeals (message_id) WHERE message_id IS NOT NULL;

            CREATE TABLE IF NOT EXISTS %I.appeal_documents (
                id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
                appeal_id    uuid NOT NULL,
                object_key   text NOT NULL,           -- object-gateway key (sealed ciphertext)
                filename     text,
                content_type text,
                size_bytes   bigint,
                sha256       text,                    -- plaintext digest captured at intake
                sealed       boolean NOT NULL DEFAULT false,
                source       text NOT NULL DEFAULT 'ATTACHMENT',  -- ATTACHMENT | CASE_DOC | PACKET
                created_at   timestamptz NOT NULL DEFAULT now()
            );
            CREATE INDEX IF NOT EXISTS appeal_docs_appeal ON %I.appeal_documents (appeal_id, created_at);

            CREATE TABLE IF NOT EXISTS %I.appeal_events (
                id         bigserial PRIMARY KEY,
                appeal_id  uuid NOT NULL,
                type       text NOT NULL,             -- RECEIVED | NOTIFIED | COLLECTED | UPLOADED | TRANSITION | ESCALATION | ASSIGNMENT | LINKED
                actor      text NOT NULL,             -- keycloak sub or 'appeals-worker'
                body       text NOT NULL DEFAULT '',
                created_at timestamptz NOT NULL DEFAULT now()
            );
            CREATE INDEX IF NOT EXISTS appeal_events_appeal ON %I.appeal_events (appeal_id, id);
        $ddl$, sch, sch, sch, sch, sch, sch, sch, sch, sch, sch);
    END LOOP;
END $$;

