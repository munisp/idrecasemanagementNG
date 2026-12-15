// Author: Patrick Munis at newwave
// appeals_test.go — pure-logic coverage for the appeal management feature:
// the role floor (ATTORNEY + PM only), the status flow, language fallback,
// deadline math, and the access guard's treatment of /appeals paths.
package main

import (
	"testing"
	"time"
)

// The requirement is explicit: the attorney and the program manager are the
// ONLY roles that access or manage appeals — not CASE_MANAGER, not the
// admins, not auditors.
func TestAppealsRoleFloor(t *testing.T) {
	cases := []struct {
		roles []string
		want  bool
	}{
		{[]string{"ATTORNEY"}, true},
		{[]string{"PM"}, true},
		{[]string{"ATTORNEY", "PM"}, true},
		{[]string{"CASE_MANAGER", "ATTORNEY"}, true}, // attorney hat wins
		{[]string{"CASE_MANAGER"}, false},
		{[]string{"FINANCE"}, false},
		{[]string{"ARBITRATOR"}, false},
		{[]string{"DOCTOR"}, false},
		{[]string{"NURSE"}, false},
		{[]string{"CODER"}, false},
		{[]string{"TENANT_ADMIN"}, false},
		{[]string{"FEDERAL_ADMIN"}, false},
		{[]string{"PLATFORM_ADMIN"}, false},
		{[]string{"STATE_AUDITOR"}, false},
		{[]string{"PARTY"}, false},
		{[]string{"TPA"}, false},
		{[]string{"HEALTH_PLAN"}, false},
		{[]string{}, false},
	}
	for _, c := range cases {
		got := hasAnyRole(principal{Roles: c.roles}, appealsRoles...)
		if got != c.want {
			t.Errorf("roles=%v: got allowed=%v, want %v", c.roles, got, c.want)
		}
	}
}

// Worker endpoints must accept the service token and nothing else — a staff
// JWT, even an attorney's, must not drive intake/collection/upload.
func TestAppealsWorkerEndpointsServiceOnly(t *testing.T) {
	cases := []struct {
		roles []string
		want  bool
	}{
		{[]string{serviceRole}, true},
		{[]string{"ATTORNEY"}, false},
		{[]string{"PM"}, false},
		{[]string{"FEDERAL_ADMIN"}, false},
		{[]string{"CASE_MANAGER"}, false},
	}
	for _, c := range cases {
		got := hasAnyRole(principal{Roles: c.roles}, serviceRole)
		if got != c.want {
			t.Errorf("roles=%v: got allowed=%v, want %v", c.roles, got, c.want)
		}
	}
}

func appealFlowAllows(from, to string) bool {
	for _, nxt := range appealFlow[from] {
		if nxt == to {
			return true
		}
	}
	return false
}

func TestAppealFlowHappyPath(t *testing.T) {
	path := []string{"RECEIVED", "ATTORNEY_NOTIFIED", "DOCS_COLLECTED", "UPLOADED_FOR_REVIEW", "IN_REVIEW", "CLOSED_UPHELD"}
	for i := 0; i < len(path)-1; i++ {
		if !appealFlowAllows(path[i], path[i+1]) {
			t.Errorf("happy path broken: %s -> %s must be legal", path[i], path[i+1])
		}
	}
	// Every non-terminal state can be withdrawn.
	for _, st := range []string{"RECEIVED", "ATTORNEY_NOTIFIED", "DOCS_COLLECTED", "UPLOADED_FOR_REVIEW", "IN_REVIEW"} {
		if !appealFlowAllows(st, "CLOSED_WITHDRAWN") {
			t.Errorf("%s must allow CLOSED_WITHDRAWN", st)
		}
	}
}

func TestAppealFlowRejectsSkipsAndRewinds(t *testing.T) {
	illegal := [][2]string{
		{"RECEIVED", "DOCS_COLLECTED"},       // attorney notification comes first
		{"RECEIVED", "IN_REVIEW"},            // no jumping to review
		{"ATTORNEY_NOTIFIED", "IN_REVIEW"},   // packet + upload come first
		{"DOCS_COLLECTED", "RECEIVED"},       // no rewind
		{"IN_REVIEW", "ATTORNEY_NOTIFIED"},   // no rewind
		{"CLOSED_UPHELD", "IN_REVIEW"},       // closed is terminal
		{"CLOSED_WITHDRAWN", "RECEIVED"},     // closed is terminal
		{"CLOSED_RESOLVED", "CLOSED_UPHELD"}, // closed is terminal
	}
	for _, pair := range illegal {
		if appealFlowAllows(pair[0], pair[1]) {
			t.Errorf("%s -> %s must be illegal", pair[0], pair[1])
		}
	}
}

func TestAppealLang(t *testing.T) {
	if appealLang("es") != "es" {
		t.Fatal("es must stay es")
	}
	if appealLang("en") != "en" {
		t.Fatal("en must stay en")
	}
	for _, other := range []string{"fr", "yo", "", "ES"} {
		if appealLang(other) != "en" {
			t.Errorf("lang %q must fall back to en", other)
		}
	}
	// Every template language carries the three messages the worker sends.
	for lang, msgs := range appealMailText {
		for _, key := range []string{"subject", "body", "escalation"} {
			if msgs[key] == "" {
				t.Errorf("appealMailText[%s][%s] is empty", lang, key)
			}
		}
	}
}

func TestAppealDeadline(t *testing.T) {
	received := time.Now().Add(-2 * time.Hour)
	if _, breached := appealDeadline(received, 1); !breached {
		t.Fatal("received 2h ago with a 1h deadline must be breached")
	}
	if _, breached := appealDeadline(received, 24); breached {
		t.Fatal("received 2h ago with a 24h deadline must not be breached")
	}
	d, _ := appealDeadline(received, 24)
	if !d.After(time.Now()) {
		t.Fatal("deadline must be in the future when not breached")
	}
}

// The access guard must keep outside accounts (PARTY/TPA/HEALTH_PLAN) off
// /appeals entirely, and the page policy must stop every staff role except
// ATTORNEY and PM at the guard, before the handler's own role floor.
func TestAppealPathsThroughAccessGuard(t *testing.T) {
	for _, extRole := range []string{"PARTY", "TPA", "HEALTH_PLAN"} {
		p := principal{Subject: "ext", Roles: []string{extRole}}
		for _, rel := range []string{"/appeals", "/appeals/2f9c6f1e-0000-4000-8000-0000000000aa"} {
			if decision, _, _ := accessDecision(p, "GET", rel); decision != "deny" {
				t.Errorf("%s GET %s: guard must deny outside accounts, got %s", extRole, rel, decision)
			}
		}
	}
	// Staff without an appeals role are stopped by the page policy on reads.
	for _, staffRole := range []string{"CASE_MANAGER", "FINANCE", "FEDERAL_ADMIN", "PLATFORM_ADMIN", "STATE_AUDITOR"} {
		p := principal{Subject: "u", Roles: []string{staffRole}}
		if decision, _, reason := accessDecision(p, "GET", "/appeals"); decision != "deny" {
			t.Errorf("%s GET /appeals: page policy must deny (got %s)", staffRole, decision)
		} else if reason == "" {
			t.Errorf("%s GET /appeals: denial must name the Appeals page", staffRole)
		}
	}
	// ATTORNEY and PM pass the guard; the handler's floor still applies.
	for _, okRole := range []string{"ATTORNEY", "PM"} {
		p := principal{Subject: "u", Roles: []string{okRole}}
		if decision, _, _ := accessDecision(p, "GET", "/appeals"); decision != "allow" {
			t.Errorf("%s GET /appeals must pass the guard, got %s", okRole, decision)
		}
	}
	// Writes are not page-policy reads: they reach the handler, which enforces
	// the same role floor on every mutation.
	cm := principal{Subject: "u", Roles: []string{"CASE_MANAGER"}}
	if decision, _, _ := accessDecision(cm, "POST", "/appeals"); decision != "allow" {
		t.Fatalf("guard should let POST /appeals reach the handler (floor lives there), got %s", decision)
	}
}
