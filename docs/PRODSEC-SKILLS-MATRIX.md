<!-- Author: Patrick Munis at newwave -->
# Product-Security Skills Coverage Matrix

Triage of the full RedHatProductSecurity/prodsec-skills library (12 ge-core +
~140 module skills, cloned 2026-11-23) against this platform. Four states:

- **APPLIED** — implemented in the 2026-11-23 wave (evidence cited).
- **COVERED** — already true of the platform before the wave (evidence cited).
- **RESIDUAL** — real, acknowledged, scheduled or accepted with rationale.
- **N/A** — technology surface does not exist on this platform.

## APPLIED this wave

| Skill | What landed |
|---|---|
| rate-limiting | `ratelimit.go`: per-principal token bucket (`RATE_LIMIT_RPS`/`RATE_LIMIT_BURST`), subject-keyed with IP fallback, 429 + Retry-After, idle-bucket sweeper. Suite T12 (3 checks): burst throttled, under-limit served, refill after cooldown. Complements the pre-existing Redis per-key limiter on anonymous surfaces (`security.go`). |
| http-security-headers | `securityheaders.go`: app-level nosniff / X-Frame-Options DENY / Referrer-Policy / Cache-Control: no-store on every API response (edge already set them; this covers direct-to-service paths). Suite T10 +4 checks. |
| jwt-token-enforcement | `KEYCLOAK_MAX_TTL_SECONDS` (default 3600): tokens whose exp−iat span exceeds the realm maximum are rejected even when signature/iss/aud pass. Suite T2 +1 check (7200s token → 401). |
| supply-chain-risk-auditor / build-yaml-misconfiguration | Every GitHub Action in all four workflows pinned to a full commit SHA (tag kept as comment); `trivy-action` moved off the deleted `0.28.0` tag to `v0.36.0`. |
| sbom-provenance | `sbom` job in `security.yml`: SPDX-JSON SBOM of the source tree via `anchore/sbom-action` (SHA-pinned), uploaded as an artifact every run. |

## COVERED (pre-existing, verified)

| Skill | Evidence |
|---|---|
| authentication / authentication-enforcement | RS256 JWKS verification with pinned issuer; audience enforced (wave 5); alg=none and HS256 confusion rejected (suite T2). |
| secure-token-handling | No token values logged (grep-verified); worker token compared with `subtle.ConstantTimeCompare`; JWKS cached 300s not tokens. |
| rbac / authorization / least-privilege-and-mediation | Role floors per route + `accessGuard` page policies + external-party own-case 404-oracle-proofing; ACCESS_DENIED decision logging. |
| input-validation-injection / request-validation | Parameterized queries (pgx), sort whitelist, `MaxBytesReader` body caps, tenant-id normalization/traversal rejection; suite T1/T6. |
| file-handling-uploads | Extension allowlist, magic-number content sniffing vs extension, ClamAV fail-closed, UUID object keys, OpenDAL gateway isolation; suite T7. |
| database-security | Schema-per-tenant isolation, migration fixpoint with fail-loud convergence, backup/restore scripts + restore drill. |
| secrets-detection-patterns | gitleaks job (full history) in ci.yml. |
| dependency-vulnerability-audit | govulncheck + cargo-audit + trivy fs scan in security.yml. |
| secure-by-design / defense-in-depth / simplicity-and-isolation | Fail-closed defaults (tenant registry, uploads, storage gateway), dedicated metrics listener, internal-token boundary vault/storage; suite T4/T10. |
| logging / logging-and-observability / observability | Hash-chained audit log, actionLog with outcome taxonomy, Prometheus metrics on a dedicated port. |
| containerization / container-hardening | All service Dockerfiles run as non-root USER (6/6 verified). |
| health-probes | `/healthz` + k8s liveness/readiness manifests under deploy/kubernetes. |
| encrypted-communication / tls-compliance | HSTS + TLS at Caddy edge; internal traffic documented as mTLS via Dapr in k8s shape. |
| web-application-security (ge-core) | CSP/nosniff/HSTS at edge (suite T11), SameSite-less bearer design (no cookie auth surface). |
| session-management-cookies | N/A-by-design done right: no cookie sessions; short-lived bearer tokens; portal logout purges Cache Storage (F4 fix, suite T11). |
| client-side-security | No source maps shipped, no secrets in portal bundle (suite T11). |
| insecure-defaults / sharp-edges | Dev secrets are disposable-stack-only and documented; production config has no safe defaults where a wrong value would be silent (TB_CLUSTER_ID). |

## RESIDUAL (acknowledged)

| Skill | State |
|---|---|
| token-lifecycle (jti revocation blacklist) | Needs IdP cooperation; Redis hooks exist. Scheduled. |
| semgrep / codeql | Not yet in CI; adding them blocking without a triage pass would produce noise-driven red builds. Scheduled as its own wave with a curated ruleset. |
| prompt-injection-mitigation (ai-systems-security) | doc-intel-py ingests untrusted documents into a local LLM; no injection screening layer yet. Scheduled. |
| software-signing / platform-integrity | Release artifact signing (cosign) not wired. Scheduled. |
| fips-compliance | Not a target for this deployment shape. |

## N/A (no such surface on this platform)

MCP/agent skills (agent-*, mcp-client-*, oauth21-*, tool-server-injection-prevention, roots/sampling/discovery/consent skills), model-registry skills, graphql-security, xml-serialization-security, kafka-amq-security (Kafka topics are outbox-relay only, no AMQ), mqtt-security, apache-camel-security, aws-security (cloud-agnostic), redis-elasticache-security (ElastiCache-specific), C/C++ fuzzing toolchain skills (aflpp, libfuzzer, safe-c-functions, compiler-hardening, address-sanitizer — no C/C++ in the stack), ruzzy (no Ruby), cargo-fuzz/atheris/property-based-testing (test-methodology skills, adopted selectively rather than as CI gates), crypto-protocol-diagram / mermaid-to-proverif (design-time tooling), operator-security (no k8s operator), helm-chart-security (raw manifests, no Helm), scc-security / pod-access-control (OpenShift SCC-specific; baseline PodSecurity covered by non-root images + probes).
