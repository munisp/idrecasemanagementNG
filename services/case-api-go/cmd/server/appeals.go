// Author: Patrick Munis at newwave
// Appeal management (2026-12-16): appeals arrive at the Appeals mailbox
// (IMAP, pulled by services/appeals-py) or are entered manually, and follow
// RECEIVED -> ATTORNEY_NOTIFIED -> DOCS_COLLECTED -> UPLOADED_FOR_REVIEW ->
// IN_REVIEW -> CLOSED_*. Only ATTORNEY and PM (program manager) may read or
// manage appeals — no other staff role, including CASE_MANAGER, gets through.
//
// Per-tenant config lives in public.program_rules.config->'appeals':
//
//	{
//	  "attorney_email":   "attorney@example.org",     // default attorney mailbox
//	  "attorney_sub":     "keycloak-sub",             // default attorney assignee
//	  "attorney_emails":  {"<sub>": "email"},         // per-attorney overrides
//	  "pm_emails":        ["pm@example.org"],         // program manager(s)
//	  "notify_hours":     24,                         // deadline: attorney notified
//	  "collect_hours":    72,                         // deadline: packet assembled
//	  "upload_hours":     120,                        // deadline: uploaded for review
//	  "ceze_endpoint":    "https://ceze.example/api/packets",  // review system
//	  "languages":        ["en", "es"]
//	}
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// appealsRoles is deliberately NOT extended with admin roles: the requirement
// is that the attorney and the program manager ("PM") are the ONLY roles on
// appeals.
var appealsRoles = []string{"ATTORNEY", "PM"}

// execer is the subset of *pgxpool.Pool / pgx.Tx appealEvent needs.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

var appealFlow = map[string][]string{
	"RECEIVED":            {"ATTORNEY_NOTIFIED", "CLOSED_WITHDRAWN"},
	"ATTORNEY_NOTIFIED":   {"DOCS_COLLECTED", "CLOSED_WITHDRAWN"},
	"DOCS_COLLECTED":      {"UPLOADED_FOR_REVIEW", "CLOSED_WITHDRAWN"},
	"UPLOADED_FOR_REVIEW": {"IN_REVIEW", "CLOSED_WITHDRAWN"},
	"IN_REVIEW":           {"CLOSED_UPHELD", "CLOSED_RESOLVED", "CLOSED_WITHDRAWN"},
}

type appealConfig struct {
	AttorneyEmail  string            `json:"attorney_email"`
	AttorneySub    string            `json:"attorney_sub"`
	AttorneyEmails map[string]string `json:"attorney_emails"`
	PMEmails       []string          `json:"pm_emails"`
	NotifyHours    int               `json:"notify_hours"`
	CollectHours   int               `json:"collect_hours"`
	UploadHours    int               `json:"upload_hours"`
	CezeEndpoint   string            `json:"ceze_endpoint"`
	Languages      []string          `json:"languages"`
}

func (s *server) appealCfg(ctx context.Context, tenant string) appealConfig {
	cfg := appealConfig{NotifyHours: 24, CollectHours: 72, UploadHours: 120, Languages: []string{"en", "es"}}
	var raw []byte
	if err := s.db.QueryRow(ctx,
		`SELECT config FROM public.program_rules WHERE tenant=$1`, tenant).Scan(&raw); err == nil {
		var wrapper struct {
			A json.RawMessage `json:"appeals"`
		}
		if json.Unmarshal(raw, &wrapper) == nil && len(wrapper.A) > 0 {
			_ = json.Unmarshal(wrapper.A, &cfg)
		}
	}
	if cfg.NotifyHours <= 0 {
		cfg.NotifyHours = 24
	}
	if cfg.CollectHours <= 0 {
		cfg.CollectHours = 72
	}
	if cfg.UploadHours <= 0 {
		cfg.UploadHours = 120
	}
	return cfg
}

func appealDeadline(received time.Time, hours int) (time.Time, bool) {
	d := received.Add(time.Duration(hours) * time.Hour)
	return d, time.Now().After(d)
}

// ---------- read endpoints (ATTORNEY + PROGRAM_MANAGER only) -----------------

func (s *server) listAppeals(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(ctxPrincipal{}).(principal)
	if !hasAnyRole(p, appealsRoles...) {
		http.Error(w, `{"error":"forbidden: appeals are restricted to the attorney and program manager roles"}`, http.StatusForbidden)
		return
	}
	tenant := r.PathValue("tenant")
	tbl := sanitizeTenant(tenant)
	status := r.URL.Query().Get("status")
	cfg := s.appealCfg(r.Context(), tenant)

	q := fmt.Sprintf(`SELECT a.id, a.appeal_number, a.status, a.source, a.from_addr, a.subject,
	        a.language, a.assigned_attorney, a.received_at, a.case_id, c.case_number
	     FROM tenant_%s.appeals a
	     LEFT JOIN tenant_%s.cases c ON c.id = a.case_id`, tbl, tbl)
	args := []any{}
	if status != "" {
		q += " WHERE a.status = $1"
		args = append(args, status)
	}
	// Requirement: the most recent appeal notice sits at the top.
	q += " ORDER BY a.received_at DESC, a.id DESC LIMIT 200"
	rows, err := s.db.Query(r.Context(), q, args...)
	if err != nil {
		http.Error(w, `{"error":"query"}`, http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var (
			id, num, st, src, lang string
			from, subj, att        *string
			received               time.Time
			caseID, caseNo         *string
		)
		if err := rows.Scan(&id, &num, &st, &src, &from, &subj, &lang, &att, &received, &caseID, &caseNo); err != nil {
			http.Error(w, `{"error":"scan"}`, http.StatusInternalServerError)
			return
		}
		notifyBy, notifyLate := appealDeadline(received, cfg.NotifyHours)
		collectBy, collectLate := appealDeadline(received, cfg.CollectHours)
		uploadBy, uploadLate := appealDeadline(received, cfg.UploadHours)
		out = append(out, map[string]any{
			"id": id, "appeal_number": num, "status": st, "source": src,
			"from": from, "subject": subj, "language": lang,
			"assigned_attorney": att, "received_at": received,
			"case_id": caseID, "case_number": caseNo,
			"deadlines": map[string]any{
				"attorney_notify_by": notifyBy, "attorney_notify_breached": notifyLate && st == "RECEIVED",
				"docs_collect_by": collectBy, "docs_collect_breached": collectLate && (st == "RECEIVED" || st == "ATTORNEY_NOTIFIED"),
				"upload_by": uploadBy, "upload_breached": uploadLate && st != "UPLOADED_FOR_REVIEW" && st != "IN_REVIEW" && !strings.HasPrefix(st, "CLOSED"),
			},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"appeals": out})
}

func (s *server) getAppeal(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(ctxPrincipal{}).(principal)
	if !hasAnyRole(p, appealsRoles...) {
		http.Error(w, `{"error":"forbidden: appeals are restricted to the attorney and program manager roles"}`, http.StatusForbidden)
		return
	}
	tenant, id := r.PathValue("tenant"), r.PathValue("appealId")
	tbl := sanitizeTenant(tenant)
	var a map[string]any
	var (
		aid                                                   string
		num, st, src, lang                                    string
		from, subj, body, att, receipt, caseID, caseNo, msgID *string
		received                                              time.Time
		notified, collected, uploaded, review, closed         *time.Time
		details                                               []byte
	)
	err := s.db.QueryRow(r.Context(), fmt.Sprintf(
		`SELECT a.id, a.appeal_number, a.status, a.source, a.message_id, a.from_addr, a.subject, a.body,
		        a.language, a.assigned_attorney, a.received_at, a.attorney_notified_at, a.docs_collected_at,
		        a.uploaded_at, a.review_started_at, a.closed_at, a.ceze_receipt, a.case_id, c.case_number, a.details
		   FROM tenant_%s.appeals a LEFT JOIN tenant_%s.cases c ON c.id = a.case_id
		  WHERE a.id = $1`, tbl, tbl), id).
		Scan(&aid, &num, &st, &src, &msgID, &from, &subj, &body, &lang, &att, &received,
			&notified, &collected, &uploaded, &review, &closed, &receipt, &caseID, &caseNo, &details)
	if err != nil {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		return
	}
	a = map[string]any{
		"appeal_number": num, "status": st, "source": src, "message_id": msgID,
		"from": from, "subject": subj, "body": body, "language": lang,
		"assigned_attorney": att, "received_at": received,
		"attorney_notified_at": notified, "docs_collected_at": collected,
		"uploaded_at": uploaded, "review_started_at": review, "closed_at": closed,
		"ceze_receipt": receipt, "case_id": caseID, "case_number": caseNo,
	}
	a["details"] = json.RawMessage(details)

	docs := []map[string]any{}
	drows, err := s.db.Query(r.Context(), fmt.Sprintf(
		`SELECT id, object_key, filename, content_type, size_bytes, sha256, sealed, source, created_at
		   FROM tenant_%s.appeal_documents WHERE appeal_id=$1 ORDER BY created_at`, tbl), id)
	if err == nil {
		defer drows.Close()
		for drows.Next() {
			var did, key, source string
			var fname, ctype, sha *string
			var size *int64
			var sealed bool
			var created time.Time
			if drows.Scan(&did, &key, &fname, &ctype, &size, &sha, &sealed, &source, &created) == nil {
				docs = append(docs, map[string]any{
					"id": did, "object_key": key, "filename": fname, "content_type": ctype,
					"size_bytes": size, "sha256": sha, "sealed": sealed, "source": source, "created_at": created,
				})
			}
		}
	}
	a["documents"] = docs

	events := []map[string]any{}
	erows, err := s.db.Query(r.Context(), fmt.Sprintf(
		`SELECT type, actor, body, created_at FROM tenant_%s.appeal_events WHERE appeal_id=$1 ORDER BY id`, tbl), id)
	if err == nil {
		defer erows.Close()
		for erows.Next() {
			var typ, actor, body string
			var at time.Time
			if erows.Scan(&typ, &actor, &body, &at) == nil {
				events = append(events, map[string]any{"type": typ, "actor": actor, "body": body, "at": at})
			}
		}
	}
	a["events"] = events
	writeJSON(w, http.StatusOK, a)
}

// ---------- notifications -----------------------------------------------------

var appealMailText = map[string]map[string]string{
	"en": {
		"subject":    "Appeal received: %s",
		"body":       "An appeal notice has been received.\n\nAppeal: %s\nFrom: %s\nSubject: %s\nCase: %s\nReceived: %s\n\nAttorney-notification deadline: %s\nDocument-collection deadline: %s\nUpload-for-review deadline: %s\n",
		"escalation": "Appeal %s has breached a processing deadline (%s). Please act.",
	},
	"es": {
		"subject":    "Apelación recibida: %s",
		"body":       "Se ha recibido un aviso de apelación.\n\nApelación: %s\nDe: %s\nAsunto: %s\nCaso: %s\nRecibida: %s\n\nPlazo de notificación al abogado: %s\nPlazo de recopilación de documentos: %s\nPlazo de carga para revisión: %s\n",
		"escalation": "La apelación %s ha incumplido un plazo de procesamiento (%s). Actúe por favor.",
	},
}

func appealLang(lang string) string {
	if _, ok := appealMailText[lang]; ok {
		return lang
	}
	return "en"
}

func appealEvent(ctx context.Context, db execer, tbl, appealID, typ, actor, body string) {
	_, _ = db.Exec(ctx, fmt.Sprintf(
		`INSERT INTO tenant_%s.appeal_events (appeal_id, type, actor, body) VALUES ($1,$2,$3,$4)`,
		tbl), appealID, typ, actor, body)
}

// notifyAppealAssigned emails + bell-notifies the assigned attorney and the
// program manager(s), in the notice language, and stamps the deadline state.
func (s *server) notifyAppealAssigned(ctx context.Context, tenant, appealID string) {
	tbl := sanitizeTenant(tenant)
	cfg := s.appealCfg(ctx, tenant)
	var num, lang string
	var from, subj, att *string
	var received time.Time
	var caseNo *string
	if err := s.db.QueryRow(ctx, fmt.Sprintf(
		`SELECT a.appeal_number, a.language, a.from_addr, a.subject, a.assigned_attorney, a.received_at, c.case_number
		   FROM tenant_%s.appeals a LEFT JOIN tenant_%s.cases c ON c.id=a.case_id WHERE a.id=$1`, tbl, tbl),
		appealID).Scan(&num, &lang, &from, &subj, &att, &received, &caseNo); err != nil {
		return
	}
	l := appealMailText[appealLang(lang)]
	notifyBy, _ := appealDeadline(received, cfg.NotifyHours)
	collectBy, _ := appealDeadline(received, cfg.CollectHours)
	uploadBy, _ := appealDeadline(received, cfg.UploadHours)
	caseRef := "(unlinked)"
	if caseNo != nil {
		caseRef = *caseNo
	}
	strv := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	body := fmt.Sprintf(l["body"], num, strv(from), strv(subj), caseRef,
		received.Format(time.RFC3339), notifyBy.Format(time.RFC3339),
		collectBy.Format(time.RFC3339), uploadBy.Format(time.RFC3339))
	subject := fmt.Sprintf(l["subject"], num)

	recipients := []string{}
	if att != nil && cfg.AttorneyEmails[*att] != "" {
		recipients = append(recipients, cfg.AttorneyEmails[*att])
	} else if cfg.AttorneyEmail != "" {
		recipients = append(recipients, cfg.AttorneyEmail)
	}
	cc := append([]string{}, cfg.PMEmails...)
	if len(recipients) > 0 {
		if err := s.sendMail(recipients, cc, subject, body); err != nil {
			appealEvent(ctx, s.db, tbl, appealID, "NOTIFY_FAILED", "case-api", err.Error())
		}
	}
	// In-app bell for the assignee + every PM marker row.
	if att != nil && *att != "" {
		_, _ = s.db.Exec(ctx, `INSERT INTO public.notifications (tenant, user_sub, type, body, link)
			VALUES ($1,$2,'ASSIGNMENT',$3,$4)`, tenant, *att, subject, "#/appeals/"+appealID)
	}
	_, _ = s.db.Exec(ctx, `INSERT INTO public.notifications (tenant, user_sub, type, body, link)
		VALUES ($1,'*','MILESTONE',$2,$3)`, tenant, subject, "#/appeals/"+appealID)
}

// ---------- mutations ----------------------------------------------------------

// createAppealCore inserts the appeal, runs assignment, notifies, and returns
// newAppealNumber builds APL-<TENANT>-<yyyymmdd-hhmmss>-<4 hex>: the
// crypto-rand suffix keeps two creations inside the same second (mailbox
// worker vs. manual record) from tripping the appeals_number unique index.
func newAppealNumber(tenant string, received time.Time) string {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand must never block intake; nanoseconds are unique enough
		// as a last-resort suffix.
		return fmt.Sprintf("APL-%s-%s-%04x", strings.ToUpper(tenant),
			received.Format("20060102-150405"), time.Now().UnixNano()&0xffff)
	}
	return fmt.Sprintf("APL-%s-%s-%s", strings.ToUpper(tenant),
		received.Format("20060102-150405"), hex.EncodeToString(b[:]))
}

// (id, appeal_number, created bool). Dedups on (message_id) for EMAIL source.
func (s *server) createAppealCore(r *http.Request, tenant string, in struct {
	CaseNumber string `json:"case_number"`
	Source     string `json:"source"`
	MessageID  string `json:"message_id"`
	From       string `json:"from"`
	Subject    string `json:"subject"`
	Body       string `json:"body"`
	Language   string `json:"language"`
	ReceivedAt string `json:"received_at"`
}, actor string) (string, string, bool, error) {
	tbl := sanitizeTenant(tenant)
	ctx := r.Context()
	src := strings.ToUpper(in.Source)
	if src == "" {
		src = "MANUAL"
	}
	lang := strings.ToLower(in.Language)
	if lang == "" {
		lang = "en"
	}
	received := time.Now().UTC()
	if in.ReceivedAt != "" {
		if t, err := time.Parse(time.RFC3339, in.ReceivedAt); err == nil {
			received = t
		}
	}
	var caseID *string
	if in.CaseNumber != "" {
		var cid string
		if err := s.db.QueryRow(ctx, fmt.Sprintf(
			`SELECT id FROM tenant_%s.cases WHERE case_number=$1`, tbl), in.CaseNumber).Scan(&cid); err == nil {
			caseID = &cid
		}
	}
	num := newAppealNumber(tenant, received)
	if in.MessageID != "" {
		var existingID, existingNum string
		if err := s.db.QueryRow(ctx, fmt.Sprintf(
			`SELECT id, appeal_number FROM tenant_%s.appeals WHERE message_id=$1`, tbl),
			in.MessageID).Scan(&existingID, &existingNum); err == nil {
			return existingID, existingNum, false, nil // already recorded — mailbox redelivery
		}
	}
	cfg := s.appealCfg(ctx, tenant)
	attorney := cfg.AttorneySub
	if attorney == "" && caseID != nil {
		// Assignment rule: fall back to the case's current assignee.
		var a string
		if err := s.db.QueryRow(ctx, fmt.Sprintf(
			`SELECT assigned_to FROM tenant_%s.cases WHERE id=$1`, tbl), *caseID).Scan(&a); err == nil {
			attorney = a
		}
	}
	var id string
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		err = s.db.QueryRow(ctx, fmt.Sprintf(
			`INSERT INTO tenant_%s.appeals (appeal_number, case_id, status, source, message_id,
			        from_addr, subject, body, language, assigned_attorney, received_at)
			 VALUES ($1,$2,'ATTORNEY_NOTIFIED',$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`, tbl),
			num, caseID, src, nilIfEmpty(in.MessageID), nilIfEmpty(in.From),
			nilIfEmpty(in.Subject), nilIfEmpty(truncate(in.Body, 20000)), lang,
			nilIfEmpty(attorney), received).Scan(&id)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
			break
		}
		// Unique collision: either the appeal number (two creations inside the
		// same second) or a mailbox redelivery that raced the pre-check above.
		// Re-run the message_id dedup first so a raced redelivery still folds
		// onto the original appeal instead of duplicating it.
		if in.MessageID != "" {
			var existingID, existingNum string
			if qerr := s.db.QueryRow(ctx, fmt.Sprintf(
				`SELECT id, appeal_number FROM tenant_%s.appeals WHERE message_id=$1`, tbl),
				in.MessageID).Scan(&existingID, &existingNum); qerr == nil {
				return existingID, existingNum, false, nil
			}
		}
		num = newAppealNumber(tenant, received)
	}
	if err != nil {
		return "", "", false, err
	}
	_, _ = s.db.Exec(ctx, fmt.Sprintf(
		`UPDATE tenant_%s.appeals SET attorney_notified_at=now() WHERE id=$1`, tbl), id)
	appealEvent(ctx, s.db, tbl, id, "RECEIVED", actor,
		fmt.Sprintf("source=%s from=%s subject=%s", src, in.From, truncate(in.Subject, 200)))
	s.notifyAppealAssigned(ctx, tenant, id)
	appealEvent(ctx, s.db, tbl, id, "NOTIFIED", actor, "attorney + PM notified")
	payload, _ := json.Marshal(map[string]any{
		"type": "appeal.received", "tenant": tenant, "appeal_id": id,
		"appeal_number": num, "case_id": caseID, "at": time.Now().UTC(),
	})
	_, _ = s.db.Exec(ctx, fmt.Sprintf(
		`INSERT INTO tenant_%s.outbox (topic, key, payload) VALUES ($1,$2,$3)`, tbl),
		fmt.Sprintf("idre.%s.appeals", tenant), id, payload)
	return id, num, true, nil
}

func (s *server) createAppeal(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(ctxPrincipal{}).(principal)
	if !hasAnyRole(p, appealsRoles...) {
		http.Error(w, `{"error":"forbidden: appeals are restricted to the attorney and program manager roles"}`, http.StatusForbidden)
		return
	}
	var in struct {
		CaseNumber string `json:"case_number"`
		Source     string `json:"source"`
		MessageID  string `json:"message_id"`
		From       string `json:"from"`
		Subject    string `json:"subject"`
		Body       string `json:"body"`
		Language   string `json:"language"`
		ReceivedAt string `json:"received_at"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, `{"error":"bad json"}`, http.StatusBadRequest)
		return
	}
	id, num, created, err := s.createAppealCore(r, r.PathValue("tenant"), in, p.Subject)
	if err != nil {
		http.Error(w, `{"error":"insert"}`, http.StatusInternalServerError)
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{"id": id, "appeal_number": num, "created": created})
}

func (s *server) transitionAppeal(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(ctxPrincipal{}).(principal)
	if !hasAnyRole(p, appealsRoles...) {
		http.Error(w, `{"error":"forbidden: appeals are restricted to the attorney and program manager roles"}`, http.StatusForbidden)
		return
	}
	var in struct {
		To string `json:"to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, `{"error":"bad json"}`, http.StatusBadRequest)
		return
	}
	tenant, id := r.PathValue("tenant"), r.PathValue("appealId")
	tbl := sanitizeTenant(tenant)
	var cur string
	if err := s.db.QueryRow(r.Context(), fmt.Sprintf(
		`SELECT status FROM tenant_%s.appeals WHERE id=$1`, tbl), id).Scan(&cur); err != nil {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		return
	}
	ok := false
	for _, nxt := range appealFlow[cur] {
		if nxt == in.To {
			ok = true
		}
	}
	if !ok {
		http.Error(w, fmt.Sprintf(`{"error":"illegal transition %s -> %s"}`, cur, in.To), http.StatusConflict)
		return
	}
	col := map[string]string{
		"DOCS_COLLECTED": "docs_collected_at", "UPLOADED_FOR_REVIEW": "uploaded_at",
		"IN_REVIEW": "review_started_at",
	}[in.To]
	set := "status=$2, updated_at=now()"
	if col != "" {
		set += ", " + col + "=now()"
	}
	if strings.HasPrefix(in.To, "CLOSED") {
		set += ", closed_at=now()"
	}
	if _, err := s.db.Exec(r.Context(), fmt.Sprintf(
		`UPDATE tenant_%s.appeals SET %s WHERE id=$1`, tbl, set), id, in.To); err != nil {
		http.Error(w, `{"error":"update"}`, http.StatusInternalServerError)
		return
	}
	appealEvent(r.Context(), s.db, tbl, id, "TRANSITION", p.Subject, cur+" -> "+in.To)
	writeJSON(w, http.StatusOK, map[string]string{"status": in.To})
}

func (s *server) assignAppeal(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(ctxPrincipal{}).(principal)
	if !hasAnyRole(p, appealsRoles...) {
		http.Error(w, `{"error":"forbidden: appeals are restricted to the attorney and program manager roles"}`, http.StatusForbidden)
		return
	}
	var in struct {
		AttorneySub string `json:"attorney_sub"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.AttorneySub == "" {
		http.Error(w, `{"error":"attorney_sub required"}`, http.StatusBadRequest)
		return
	}
	tenant, id := r.PathValue("tenant"), r.PathValue("appealId")
	tbl := sanitizeTenant(tenant)
	if _, err := s.db.Exec(r.Context(), fmt.Sprintf(
		`UPDATE tenant_%s.appeals SET assigned_attorney=$2, updated_at=now() WHERE id=$1`, tbl),
		id, in.AttorneySub); err != nil {
		http.Error(w, `{"error":"update"}`, http.StatusInternalServerError)
		return
	}
	appealEvent(r.Context(), s.db, tbl, id, "ASSIGNMENT", p.Subject, "assigned to "+in.AttorneySub)
	s.notifyAppealAssigned(r.Context(), tenant, id)
	writeJSON(w, http.StatusOK, map[string]string{"status": "assigned"})
}

func (s *server) linkAppeal(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(ctxPrincipal{}).(principal)
	if !hasAnyRole(p, appealsRoles...) {
		http.Error(w, `{"error":"forbidden: appeals are restricted to the attorney and program manager roles"}`, http.StatusForbidden)
		return
	}
	var in struct {
		CaseNumber string `json:"case_number"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.CaseNumber == "" {
		http.Error(w, `{"error":"case_number required"}`, http.StatusBadRequest)
		return
	}
	tenant, id := r.PathValue("tenant"), r.PathValue("appealId")
	tbl := sanitizeTenant(tenant)
	var caseID string
	if err := s.db.QueryRow(r.Context(), fmt.Sprintf(
		`SELECT id FROM tenant_%s.cases WHERE case_number=$1`, tbl), in.CaseNumber).Scan(&caseID); err != nil {
		http.Error(w, `{"error":"case not found"}`, http.StatusNotFound)
		return
	}
	if _, err := s.db.Exec(r.Context(), fmt.Sprintf(
		`UPDATE tenant_%s.appeals SET case_id=$2, updated_at=now() WHERE id=$1`, tbl), id, caseID); err != nil {
		http.Error(w, `{"error":"update"}`, http.StatusInternalServerError)
		return
	}
	appealEvent(r.Context(), s.db, tbl, id, "LINKED", p.Subject, "linked to "+in.CaseNumber)
	writeJSON(w, http.StatusOK, map[string]string{"status": "linked", "case_id": caseID})
}

// ---------- worker endpoints (service token only) ------------------------------

func (s *server) appealIntake(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(ctxPrincipal{}).(principal)
	if !hasAnyRole(p, serviceRole) {
		http.Error(w, `{"error":"forbidden: worker token required"}`, http.StatusForbidden)
		return
	}
	var in struct {
		CaseNumber  string `json:"case_number"`
		Source      string `json:"source"`
		MessageID   string `json:"message_id"`
		From        string `json:"from"`
		Subject     string `json:"subject"`
		Body        string `json:"body"`
		Language    string `json:"language"`
		ReceivedAt  string `json:"received_at"`
		Attachments []struct {
			ObjectKey   string `json:"object_key"`
			Filename    string `json:"filename"`
			ContentType string `json:"content_type"`
			SizeBytes   int64  `json:"size_bytes"`
			SHA256      string `json:"sha256"`
			Sealed      bool   `json:"sealed"`
		} `json:"attachments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, `{"error":"bad json"}`, http.StatusBadRequest)
		return
	}
	in.Source = "EMAIL"
	tenant := r.PathValue("tenant")
	id, num, created, err := s.createAppealCore(r, tenant, struct {
		CaseNumber string `json:"case_number"`
		Source     string `json:"source"`
		MessageID  string `json:"message_id"`
		From       string `json:"from"`
		Subject    string `json:"subject"`
		Body       string `json:"body"`
		Language   string `json:"language"`
		ReceivedAt string `json:"received_at"`
	}{in.CaseNumber, in.Source, in.MessageID, in.From, in.Subject, in.Body, in.Language, in.ReceivedAt}, "appeals-worker")
	if err != nil {
		http.Error(w, `{"error":"insert"}`, http.StatusInternalServerError)
		return
	}
	tbl := sanitizeTenant(tenant)
	if created {
		for _, att := range in.Attachments {
			_, _ = s.db.Exec(r.Context(), fmt.Sprintf(
				`INSERT INTO tenant_%s.appeal_documents
				   (appeal_id, object_key, filename, content_type, size_bytes, sha256, sealed, source)
				 VALUES ($1,$2,$3,$4,$5,$6,$7,'ATTACHMENT')`, tbl),
				id, att.ObjectKey, nilIfEmpty(att.Filename), nilIfEmpty(att.ContentType),
				att.SizeBytes, nilIfEmpty(att.SHA256), att.Sealed)
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"id": id, "appeal_number": num, "created": created})
}

// appealWorkerConfig hands the appeals worker the tenant's appeal config
// (mailbox + CEZE endpoint + deadlines) without giving it program_rules read.
func (s *server) appealWorkerConfig(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(ctxPrincipal{}).(principal)
	if !hasAnyRole(p, serviceRole) {
		http.Error(w, `{"error":"forbidden: worker token required"}`, http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, s.appealCfg(r.Context(), r.PathValue("tenant")))
}

// appealCollected: worker assembled the review packet (notice + attachments +
// referenced case documents) and stored it; DOCS_COLLECTED.
func (s *server) appealCollected(w http.ResponseWriter, r *http.Request) {
	s.appealWorkerTransition(w, r, "DOCS_COLLECTED", "COLLECTED")
}

// appealUploaded: worker pushed the packet to the review system (CEZE) and
// got a receipt; UPLOADED_FOR_REVIEW. The attorney then starts the review.
func (s *server) appealUploaded(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Receipt string `json:"ceze_receipt"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	if in.Receipt != "" {
		tenant, id := r.PathValue("tenant"), r.PathValue("appealId")
		_, _ = s.db.Exec(r.Context(), fmt.Sprintf(
			`UPDATE tenant_%s.appeals SET ceze_receipt=$2 WHERE id=$1`, sanitizeTenant(tenant)), id, in.Receipt)
	}
	s.appealWorkerTransition(w, r, "UPLOADED_FOR_REVIEW", "UPLOADED")
}

func (s *server) appealWorkerTransition(w http.ResponseWriter, r *http.Request, to, eventType string) {
	p := r.Context().Value(ctxPrincipal{}).(principal)
	if !hasAnyRole(p, serviceRole) {
		http.Error(w, `{"error":"forbidden: worker token required"}`, http.StatusForbidden)
		return
	}
	tenant, id := r.PathValue("tenant"), r.PathValue("appealId")
	tbl := sanitizeTenant(tenant)
	var cur string
	if err := s.db.QueryRow(r.Context(), fmt.Sprintf(
		`SELECT status FROM tenant_%s.appeals WHERE id=$1`, tbl), id).Scan(&cur); err != nil {
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		return
	}
	ok := false
	for _, nxt := range appealFlow[cur] {
		if nxt == to {
			ok = true
		}
	}
	if !ok {
		http.Error(w, fmt.Sprintf(`{"error":"illegal transition %s -> %s"}`, cur, to), http.StatusConflict)
		return
	}
	col := map[string]string{"DOCS_COLLECTED": "docs_collected_at", "UPLOADED_FOR_REVIEW": "uploaded_at"}[to]
	if _, err := s.db.Exec(r.Context(), fmt.Sprintf(
		`UPDATE tenant_%s.appeals SET status=$2, updated_at=now(), %s=now() WHERE id=$1`,
		tbl, col), id, to); err != nil {
		http.Error(w, `{"error":"update"}`, http.StatusInternalServerError)
		return
	}
	appealEvent(r.Context(), s.db, tbl, id, eventType, "appeals-worker", to)
	writeJSON(w, http.StatusOK, map[string]string{"status": to})
}

// appealPendingWork: worker poll — appeals waiting on the packet build
// (ATTORNEY_NOTIFIED) or the CEZE upload (DOCS_COLLECTED), with documents.
func (s *server) appealPendingWork(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(ctxPrincipal{}).(principal)
	if !hasAnyRole(p, serviceRole) {
		http.Error(w, `{"error":"forbidden: worker token required"}`, http.StatusForbidden)
		return
	}
	tenant := r.PathValue("tenant")
	tbl := sanitizeTenant(tenant)
	rows, err := s.db.Query(r.Context(), fmt.Sprintf(
		`SELECT a.id, a.appeal_number, a.status, a.case_id::text, a.language
		   FROM tenant_%s.appeals a
		  WHERE a.status IN ('ATTORNEY_NOTIFIED','DOCS_COLLECTED')
		  ORDER BY a.received_at`, tbl))
	if err != nil {
		http.Error(w, `{"error":"query"}`, http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, num, st, lang string
		var caseID *string
		if rows.Scan(&id, &num, &st, &caseID, &lang) != nil {
			continue
		}
		docs := []map[string]any{}
		drows, err := s.db.Query(r.Context(), fmt.Sprintf(
			`SELECT object_key, filename, sealed FROM tenant_%s.appeal_documents
			  WHERE appeal_id=$1 ORDER BY created_at`, tbl), id)
		if err == nil {
			for drows.Next() {
				var key string
				var fname *string
				var sealed bool
				if drows.Scan(&key, &fname, &sealed) == nil {
					docs = append(docs, map[string]any{"object_key": key, "filename": fname, "sealed": sealed})
				}
			}
			drows.Close()
		}
		out = append(out, map[string]any{
			"id": id, "appeal_number": num, "status": st, "case_id": caseID,
			"language": lang, "documents": docs,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"appeals": out})
}

// appealEscalations: worker sweep — breach a deadline, PM + attorney get one
// escalation per appeal per deadline kind (tracked in details.escalated[]).
func (s *server) appealEscalations(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(ctxPrincipal{}).(principal)
	if !hasAnyRole(p, serviceRole) {
		http.Error(w, `{"error":"forbidden: worker token required"}`, http.StatusForbidden)
		return
	}
	tenant := r.PathValue("tenant")
	tbl := sanitizeTenant(tenant)
	cfg := s.appealCfg(r.Context(), tenant)
	rows, err := s.db.Query(r.Context(), fmt.Sprintf(
		`SELECT id, appeal_number, status, language, assigned_attorney, received_at, details
		   FROM tenant_%s.appeals WHERE closed_at IS NULL`, tbl))
	if err != nil {
		http.Error(w, `{"error":"query"}`, http.StatusInternalServerError)
		return
	}
	type row struct {
		id, num, st, lang string
		att               *string
		received          time.Time
		details           []byte
	}
	var open []row
	for rows.Next() {
		var rw row
		if rows.Scan(&rw.id, &rw.num, &rw.st, &rw.lang, &rw.att, &rw.received, &rw.details) == nil {
			open = append(open, rw)
		}
	}
	rows.Close()
	escalated := 0
	for _, rw := range open {
		var det struct {
			Escalated []string `json:"escalated"`
		}
		_ = json.Unmarshal(rw.details, &det)
		checks := []struct {
			kind     string
			breached bool
		}{
			{"ATTORNEY_NOTIFY", rw.st == "RECEIVED" && time.Now().After(rw.received.Add(time.Duration(cfg.NotifyHours)*time.Hour))},
			{"DOCS_COLLECT", (rw.st == "RECEIVED" || rw.st == "ATTORNEY_NOTIFIED") && time.Now().After(rw.received.Add(time.Duration(cfg.CollectHours)*time.Hour))},
			{"UPLOAD", (rw.st != "UPLOADED_FOR_REVIEW" && rw.st != "IN_REVIEW") && time.Now().After(rw.received.Add(time.Duration(cfg.UploadHours)*time.Hour))},
		}
		for _, c := range checks {
			if !c.breached || contains(det.Escalated, c.kind) {
				continue
			}
			l := appealMailText[appealLang(rw.lang)]
			msg := fmt.Sprintf(l["escalation"], rw.num, c.kind)
			if len(cfg.PMEmails) > 0 {
				_ = s.sendMail(cfg.PMEmails, nil, "ESCALATION: "+rw.num, msg)
			}
			_, _ = s.db.Exec(r.Context(), `INSERT INTO public.notifications (tenant, user_sub, type, body, link)
				VALUES ($1,'*','SLA_BREACH',$2,$3)`, tenant, msg, "#/appeals/"+rw.id)
			appealEvent(r.Context(), s.db, tbl, rw.id, "ESCALATION", "appeals-worker", c.kind)
			det.Escalated = append(det.Escalated, c.kind)
			raw, _ := json.Marshal(det)
			_, _ = s.db.Exec(r.Context(), fmt.Sprintf(
				`UPDATE tenant_%s.appeals SET details=$2, updated_at=now() WHERE id=$1`, tbl), rw.id, raw)
			escalated++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"escalated": escalated})
}
