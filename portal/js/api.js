// Author: Patrick Munis at newwave
// api.js — typed fetch wrapper: JWT + tenant scoping + offline awareness.
const Api = (() => {
  let tenant = localStorage.getItem("idre.tenant") || null;

  function setTenant(t) { tenant = t; localStorage.setItem("idre.tenant", t); }
  function getTenant() { return tenant; }

  async function req(method, path, body, isForm) {
    const tok = await Auth.token();
    if (!tok) throw new Error("unauthenticated");
    const headers = { Authorization: `Bearer ${tok}` };
    if (body && !isForm) headers["Content-Type"] = "application/json";
    const resp = await fetch(window.IDRE_CONFIG.apiBase + path, {
      method, headers,
      body: isForm ? body : body ? JSON.stringify(body) : undefined,
    });
    if (resp.status === 401) { Auth.login(); throw new Error("redirecting"); }
    const data = resp.headers.get("content-type")?.includes("json") ? await resp.json() : await resp.text();
    if (!resp.ok) {
      const msg = typeof data === "object" && data.error ? data.error : `HTTP ${resp.status}`;
      const err = new Error(msg); err.status = resp.status; err.data = data; throw err;
    }
    return data;
  }

  // reqRaw: raw-text bodies (NACHA return files are not JSON).
  async function reqRaw(method, path, raw) {
    const tok = await Auth.token();
    if (!tok) throw new Error("unauthenticated");
    const resp = await fetch(window.IDRE_CONFIG.apiBase + path, {
      method, headers: { Authorization: `Bearer ${tok}`, "Content-Type": "text/plain" }, body: raw,
    });
    if (resp.status === 401) { Auth.login(); throw new Error("redirecting"); }
    const data = resp.headers.get("content-type")?.includes("json") ? await resp.json() : await resp.text();
    if (!resp.ok) throw new Error(typeof data === "object" && data.error ? data.error : `HTTP ${resp.status}`);
    return data;
  }

  async function download(path, fallbackName) {
    const tok = await Auth.token();
    if (!tok) throw new Error("unauthenticated");
    const resp = await fetch(window.IDRE_CONFIG.apiBase + path, { headers: { Authorization: `Bearer ${tok}` } });
    if (resp.status === 401) { Auth.login(); throw new Error("redirecting"); }
    if (!resp.ok) throw new Error(`download failed (HTTP ${resp.status})`);
    const cd = resp.headers.get("content-disposition") || "";
    const name = (cd.match(/filename="?([^"]+)"?/) || [])[1] || fallbackName || "download";
    const blobUrl = URL.createObjectURL(await resp.blob());
    const a = document.createElement("a");
    a.href = blobUrl; a.download = name;
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(() => URL.revokeObjectURL(blobUrl), 10000);
  }

  const t = () => `/v1/tenants/${tenant}`;
  // query-string builder: drops empty values, returns "" or "?a=1&b=2"
  const qs = (params) => {
    const s = new URLSearchParams(Object.entries(params).filter(([, v]) => v !== "" && v != null)).toString();
    return s ? `?${s}` : "";
  };
  return {
    setTenant, getTenant,
    cases: {
      // Keyset-paginated: {cases, next_cursor, total}. Legacy bare-array
      // responses are normalized so older backends still work.
      list: (params = {}) => {
        const qs = new URLSearchParams(Object.entries(params).filter(([, v]) => v)).toString();
        return req("GET", `${t()}/cases${qs ? "?" + qs : ""}`)
          .then((r) => (Array.isArray(r) ? { cases: r, next_cursor: "", total: r.length } : r));
      },
      get: (id) => req("GET", `${t()}/cases/${id}`),
      prefill: (docId) => req("GET", `${t()}/cases/prefill${docId ? `?doc_id=${encodeURIComponent(docId)}` : ""}`),
      nextAction: (id) => req("GET", `${t()}/cases/${id}/next-action`),
      attention: () => req("GET", `${t()}/cases/attention`),
      queuesSummary: () => req("GET", `${t()}/queues/summary`),
      telemetryMetrics: (days = 30) => req("GET", `${t()}/telemetry/metrics?days=${days}`),
      telemetryPaths: (days = 30, workflow = "") => req("GET", `${t()}/telemetry/paths?days=${days}${workflow ? `&workflow=${encodeURIComponent(workflow)}` : ""}`),
      telemetryActionStats: (days = 90) => req("GET", `${t()}/telemetry/action-stats?days=${days}`),
      telemetryPrefillStats: (days = 90) => req("GET", `${t()}/telemetry/prefill-stats?days=${days}`),
      analyticsTransitions: (axis = "lifecycle") => req("GET", `${t()}/analytics/transitions?axis=${axis}`),
      docReviewQueue: () => req("GET", `${t()}/documents/review-queue`),
      ackDoc: (caseId, docId) => req("POST", `${t()}/cases/${caseId}/documents/${docId}/acknowledge`, {}),
      initiate: (payload) => req("POST", `${t()}/cases/initiate`, payload),
      signal: (id, signal, data) => req("POST", `${t()}/cases/${id}/signal`, { signal, data }),
      benchmarks: (id) => req("GET", `${t()}/cases/${id}/benchmarks`),
      winProbability: (id) => req("GET", `${t()}/cases/${id}/win-probability`),
      batchable: (id) => req("GET", `${t()}/cases/${id}/batchable`),
      upload: (id, file, sealed, folder) => {
        const fd = new FormData();
        fd.append("file", file);
        if (sealed) fd.append("sealed", "true");
        if (folder) fd.append("folder", folder);
        return req("POST", `${t()}/cases/${id}/documents`, fd, true);
      },
      moveDoc: (id, docId, folder) => req("PATCH", `${t()}/cases/${id}/documents/${docId}`, { folder }),
      zipUrl: (id) => `${t()}/cases/${id}/documents.zip`,
      setDetails: (id, details) => req("PATCH", `${t()}/cases/${id}/details`, details),
      lettergen: (id, templateKey) => req("POST", `${t()}/cases/${id}/lettergen/${templateKey}`),
      documents: (id) => req("GET", `${t()}/cases/${id}/documents`),
      timeAdd: (id, p) => req("POST", `${t()}/cases/${id}/time`, p),
      timeList: (id) => req("GET", `${t()}/cases/${id}/time`),
    // Personal timesheet: daily entry screen with day/week/month totals.
    time: {
      mine: (from, to) => req("GET", `${t()}/time/mine${from||to ? `?from=${from||""}&to=${to||""}` : ""}`),
      summary: () => req("GET", `${t()}/time/summary`),
      update: (id, p) => req("PUT", `${t()}/time/${id}`, p),
      remove: (id) => req("DELETE", `${t()}/time/${id}`),
    },
      analysis: (id, docId) => req("GET", `${t()}/cases/${id}/documents/${docId}/analysis`),
      analysisFeedback: (id, docId, p) => req("POST", `${t()}/cases/${id}/documents/${docId}/analysis/feedback`, p),
      downloadUrl: (id, docId) => `${t()}/cases/${id}/documents/${docId}/download`,
      activities: (id) => req("GET", `${t()}/cases/${id}/activities`),
    },
    onboarding: {
      submit: (payload) => req("POST", `${t()}/onboarding/applications`, payload),
      list: () => req("GET", `${t()}/onboarding/applications`),
      decide: (id, decision, reason) => req("POST", `${t()}/onboarding/applications/${id}/decision`, { decision, reason }),
    },
    voice: {
      intake: () => req("GET", `${t()}/voice/intake`),
      logs: () => req("GET", `${t()}/voice/logs`),
      outbound: (to, caseNumber, script) =>
        req("POST", `${t()}/voice/outbound`, { to, case_number: caseNumber, script }),
    },
    reports: {
      sla: () => req("GET", `${t()}/reports/sla`),
      summary: () => req("GET", `${t()}/reports/summary`),
    },
    crm: {
      // Offset-paginated: {accounts, total, next_offset} (next_offset = -1 at end).
      accounts: (type, params = {}) => {
        const qs = new URLSearchParams({ ...(type ? { type } : {}), ...params }).toString();
        return req("GET", `${t()}/accounts${qs ? "?" + qs : ""}`)
          .then((r) => (Array.isArray(r) ? { accounts: r, total: r.length, next_offset: -1 } : r));
      },
      createAccount: (p) => req("POST", `${t()}/accounts`, p),
      account360: (id) => req("GET", `${t()}/accounts/${id}/360`),
      // Entity 360: cross-rail organization aggregate (TPA / provider / health plan).
      entitySearch: (q) => req("GET", `${t()}/entities?q=${encodeURIComponent(q)}`),
      entityCreate: (body) => req("POST", `${t()}/entities`, body),
      entityLookup: (source_table, source_id) => req("GET", `${t()}/entity360/lookup?source_table=${encodeURIComponent(source_table)}&source_id=${encodeURIComponent(source_id)}`),
      entity360: (id) => req("GET", `${t()}/entity360/${id}`),
      entityLink: (id, body) => req("POST", `${t()}/entities/${id}/links`, body),
      entityUnlink: (id, linkId) => req("DELETE", `${t()}/entities/${id}/links/${linkId}`),
      entitySourceSearch: (q) => req("GET", `${t()}/entities/sources/search?q=${encodeURIComponent(q)}`),
      entityMerge: (id, intoId) => req("POST", `${t()}/entities/${id}/merge`, { into_id: intoId }),
      entityOutreach: (minCases, quietDays) => req("GET", `${t()}/entity360/outreach?min_cases=${minCases || 3}&quiet_days=${quietDays || 90}`),
      entityGraph: (id) => req("GET", `${t()}/entity360/${id}/graph`),
      createLead: (body) => req("POST", `${t()}/leads`, body),
      createContact: (p) => req("POST", `${t()}/contacts`, p),
      leads: (params = {}) => {
        const qs = new URLSearchParams(params).toString();
        return req("GET", `${t()}/leads${qs ? "?" + qs : ""}`)
          .then((r) => (Array.isArray(r) ? { leads: r, total: r.length, next_offset: -1 } : r));
      },
      convertLead: (id, type) => req("POST", `${t()}/leads/${id}/convert`, { type }),
      tasks: (mine, params = {}) => {
        const qs = new URLSearchParams({ ...(mine ? { mine: "true" } : {}), ...params }).toString();
        return req("GET", `${t()}/tasks${qs ? "?" + qs : ""}`)
          .then((r) => (Array.isArray(r) ? { tasks: r, total: r.length, next_offset: -1 } : r));
      },
      createTask: (p) => req("POST", `${t()}/tasks`, p),
      completeTask: (id) => req("POST", `${t()}/tasks/${id}/complete`),
      addNote: (p) => req("POST", `${t()}/notes`, p),
      search: (q) => req("GET", `${t()}/search?q=${encodeURIComponent(q)}`),
    },
    cm: {
      assign: (caseId, role, assignee) => req("POST", `${t()}/cases/${caseId}/assign`, { role, assignee }),
      escalate: (caseId, clock, detail) => req("POST", `${t()}/cases/${caseId}/escalate`, { clock, detail }),
      relate: (p) => req("POST", `${t()}/cases/relate`, p),
      relationships: (caseId) => req("GET", `${t()}/cases/${caseId}/relationships`),
      checklist: (caseId) => req("GET", `${t()}/cases/${caseId}/checklist`),
      checkItem: (itemId) => req("POST", `${t()}/checklists/${itemId}/check`),
      calendar: () => req("GET", `${t()}/calendar`),
      notifications: () => req("GET", `${t()}/notifications`),
      readNotif: (id) => req("POST", `${t()}/notifications/${id}/read`),
      views: () => req("GET", `${t()}/views`),
      saveView: (p) => req("POST", `${t()}/views`, p),
      clocks: (id) => req("GET", `${t()}/cases/${id}/clocks`),
      allClocks: () => req("GET", `${t()}/cases/clocks`),
      bulk: (p) => req("POST", `${t()}/cases/bulk`, p),
      grabNext: () => req("POST", `${t()}/queues/grab-next`),
      letter: (caseId, template, qs) => req("POST", `${t()}/cases/${caseId}/letters/${template}${qs || ""}`),
    },
    // Appeal management — server restricts every one of these to ATTORNEY + PM.
    appeals: {
      list: (status) => req("GET", `${t()}/appeals${status ? "?status=" + encodeURIComponent(status) : ""}`),
      get: (id) => req("GET", `${t()}/appeals/${id}`),
      create: (p) => req("POST", `${t()}/appeals`, p),
      transition: (id, to) => req("POST", `${t()}/appeals/${id}/transition`, { to }),
      assign: (id, attorney_sub) => req("POST", `${t()}/appeals/${id}/assign`, { attorney_sub }),
      link: (id, case_number) => req("POST", `${t()}/appeals/${id}/link`, { case_number }),
    },
    graph: {
      ask: (question, k) => req("POST", `${t()}/graph/ask`, { question, k }),
      feedback: (logId, rating) => req("POST", `${t()}/graph/feedback`, { log_id: logId, rating }),
      related: (caseId) => req("GET", `${t()}/cases/${caseId}/related`),
      neighbors: (caseId) => req("GET", `${t()}/cases/${caseId}/graph-neighbors`),
      sync: () => req("POST", `${t()}/graph/sync`),
      train: (epochs) => req("POST", `${t()}/graph/train`, epochs ? { epochs } : {}),
    },
    prefs: {
      all: () => req("GET", `${t()}/prefs`),
      put: (key, value) => req("PUT", `${t()}/prefs`, { key, value }),
    },
    program: {
      get: () => req("GET", `${t()}/program`),
      manifest: () => req("GET", `${t()}/manifest`),
      opsDashboard: () => req("GET", `${t()}/ops/dashboard`),
      caseFinancials: (caseId) => req("GET", `${t()}/cases/${caseId}/financials`),
      // Service-fee invoicing engine
      billingGenerate: (params, body) => req("POST", `${t()}/billing/invoices${qs(params || {})}`, body || {}),
      billingList: (opts) => req("GET", `${t()}/billing/invoices${qs(opts || {})}`),
      billingGet: (id) => req("GET", `${t()}/billing/invoices/${id}`),
      billingAct: (id, action) => req("POST", `${t()}/billing/invoices/${id}/${action}`, {}),
      billingPay: (id, body) => req("POST", `${t()}/billing/invoices/${id}/payments`, body),
      billingExport: async (id) => download(`${t()}/billing/invoices/${id}/export`, "invoice.csv"),
      // Reconciliation engine + adapters
      reconImportCsv: (mapping, file) => {
        const fd = new FormData();
        fd.append("source", "csv_generic"); fd.append("mapping", mapping); fd.append("file", file);
        return req("POST", `${t()}/recon/import`, fd, true);
      },
      reconFetch: (feed) => req("POST", `${t()}/recon/import`, { source: "http_json", feed }),
      reconMatch: (id) => req("POST", `${t()}/recon/batches/${id}/match`, {}),
      reconBatches: () => req("GET", `${t()}/recon/batches`),
      reconBatch: (id) => req("GET", `${t()}/recon/batches/${id}`),
      reconResolve: (itemId, body) => req("POST", `${t()}/recon/items/${itemId}/resolve`, body),
      reconSummary: (opts) => req("GET", `${t()}/recon/summary${qs(opts || {})}`),
      // AR/AP subledger
      receivablesAging: (asOf) => req("GET", `${t()}/arap/receivables${qs(asOf ? { as_of: asOf } : {})}`),
      payablesList: (status, asOf) => req("GET", `${t()}/arap/payables${qs({ status: status || "OPEN", ...(asOf ? { as_of: asOf } : {}) })}`),
      payableCreate: (body) => req("POST", `${t()}/arap/payables`, body),
      payableAct: (id, action, body) => req("POST", `${t()}/arap/payables/${id}/${action}`, body || {}),
      arapSummary: (asOf) => req("GET", `${t()}/arap/summary${qs(asOf ? { as_of: asOf } : {})}`),
      nachaPayout: (body) => req("POST", `${t()}/arap/payouts/nacha`, body || {}),
      payoutBatches: () => req("GET", `${t()}/arap/payouts`),
      payoutBatchFile: (id) => req("GET", `${t()}/arap/payouts/${id}/file`),
      // Third-party administrators (file/track on behalf of initiating parties)
      tpaRegister: (body) => req("POST", "/api/public/tpa/register", body),
      tpaClaim: (code) => req("POST", `${t()}/tpa/claim`, { code }),
      tpaMe: () => req("GET", `${t()}/tpa/me`),
      tpaClients: () => req("GET", `${t()}/tpa/clients`),
      tpaAddClient: (body) => req("POST", `${t()}/tpa/clients`, body),
      tpaClientStatus: (id, status) => req("POST", `${t()}/tpa/clients/${id}/status`, { status }),
      tpaIntake: (body) => req("POST", `${t()}/tpa/intake`, body),
      tpaDashboard: (tpaId) => req("GET", `${t()}/tpa/dashboard${qs(tpaId ? { tpa_id: tpaId } : {})}`),
      adminTpas: () => req("GET", `${t()}/admin/tpas`),
      adminTpaStatus: (id, status) => req("POST", `${t()}/admin/tpas/${id}/status`, { status }),
      tpaOnboarding: () => req("GET", `${t()}/tpa/onboarding`),
      tpaClientProfile: (clientId, body) => req("PUT", `${t()}/tpa/clients/${clientId}/profile`, body),
      tpaImportClients: (file) => {
        const fd = new FormData();
        fd.append("file", file);
        return req("POST", `${t()}/tpa/clients/import`, fd, true);
      },
      tpaPayments: (clientId) => req("GET", `${t()}/tpa/clients/${clientId}/payments`),
      tpaAddPayment: (clientId, body) => req("POST", `${t()}/tpa/clients/${clientId}/payments`, body),
      tpaCreatePackage: (clientId, mode) => req("POST", `${t()}/tpa/clients/${clientId}/packages`, { mode }),
      tpaPackage: (packageId) => req("GET", `${t()}/tpa/packages/${packageId}`),
      tpaAttachDoc: (packageId, slot, file) => {
        const fd = new FormData();
        fd.append("slot", slot);
        fd.append("file", file);
        return req("POST", `${t()}/tpa/packages/${packageId}/docs`, fd, true);
      },
      tpaUploadMerged: (packageId, file) => {
        const fd = new FormData();
        fd.append("file", file);
        return req("POST", `${t()}/tpa/packages/${packageId}/merged`, fd, true);
      },
      tpaBulkPackages: (file) => {
        const fd = new FormData();
        fd.append("file", file);
        return req("POST", `${t()}/tpa/packages/bulk`, fd, true);
      },
      healthPlanRegister: (body) => req("POST", "/api/public/healthplan/register", body),
      hpClaim: (code) => req("POST", `${t()}/hp/claim`, { code }),
      hpMe: () => req("GET", `${t()}/hp/me`),
      hpOnboarding: () => req("GET", `${t()}/hp/onboarding`),
      hpAddParty: (body) => req("POST", `${t()}/hp/parties`, body),
      hpPartyProfile: (partyId, body) => req("PUT", `${t()}/hp/parties/${partyId}/profile`, body),
      hpImportParties: (file) => {
        const fd = new FormData();
        fd.append("file", file);
        return req("POST", `${t()}/hp/parties/import`, fd, true);
      },
      hpPayments: (partyId) => req("GET", `${t()}/hp/parties/${partyId}/payments`),
      hpAddPayment: (partyId, body) => req("POST", `${t()}/hp/parties/${partyId}/payments`, body),
      hpCreatePackage: (partyId, mode) => req("POST", `${t()}/hp/parties/${partyId}/packages`, { mode }),
      hpPackage: (packageId) => req("GET", `${t()}/hp/packages/${packageId}`),
      hpAttachDoc: (packageId, slot, file) => {
        const fd = new FormData();
        fd.append("slot", slot);
        fd.append("file", file);
        return req("POST", `${t()}/hp/packages/${packageId}/docs`, fd, true);
      },
      hpUploadMerged: (packageId, file) => {
        const fd = new FormData();
        fd.append("file", file);
        return req("POST", `${t()}/hp/packages/${packageId}/merged`, fd, true);
      },
      hpBulkPackages: (file) => {
        const fd = new FormData();
        fd.append("file", file);
        return req("POST", `${t()}/hp/packages/bulk`, fd, true);
      },
      hpIntake: (body) => req("POST", `${t()}/hp/intake`, body),
      adminHealthPlans: () => req("GET", `${t()}/admin/healthplans`),
      adminHealthPlanStatus: (id, status) => req("POST", `${t()}/admin/healthplans/${id}/status`, { status }),

      pingPresence: (name) => req("POST", `${t()}/presence/ping`, { name }),
      saveManifest: (manifest, note) => req("PUT", `${t()}/manifest`, { manifest, note }),
      rules: () => req("GET", `${t()}/rules`),
      saveRules: (rules, note) => req("PUT", `${t()}/rules`, { rules, note }),
      rulesAudit: () => req("GET", `${t()}/rules/audit`),
      setDate: (caseId, key, value) => req("POST", `${t()}/cases/${caseId}/program-date`, { key, value }),
      setStatus: (caseId, p) => req("POST", `${t()}/cases/${caseId}/status`, p),
      eligibility: (caseId, p) => req("POST", `${t()}/cases/${caseId}/eligibility`, p),
      eligibilityAuto: (caseId) => req("POST", `${t()}/cases/${caseId}/eligibility/auto`),
      copilotBrief: (caseId) => req("POST", `${t()}/cases/${caseId}/copilot/brief`),
      copilotBriefLatest: (caseId) => req("GET", `${t()}/cases/${caseId}/copilot/brief`),
      copilotDraft: (caseId, kind, instructions) => req("POST", `${t()}/cases/${caseId}/copilot/draft`, { kind, instructions }),
      copilotProposeActions: (caseId) => req("POST", `${t()}/cases/${caseId}/copilot/actions`),
      copilotListActions: (caseId) => req("GET", `${t()}/cases/${caseId}/copilot/actions`),
      copilotDecideActions: (caseId, batchId, decision) => req("POST", `${t()}/cases/${caseId}/copilot/actions/${batchId}/decision`, { decision }),
      copilotChat: (caseId, message) => req("POST", `${t()}/cases/${caseId}/copilot/chat`, { message }),
      copilotChatHistory: (caseId) => req("GET", `${t()}/cases/${caseId}/copilot/chat`),
      briefing: () => req("GET", `${t()}/assistant/briefing`),
      eligibilityHistory: (caseId) => req("GET", `${t()}/cases/${caseId}/eligibility`),
      optOut: (caseId, eligible, rationale) => req("POST", `${t()}/cases/${caseId}/opt-out`, { eligible, rationale }),
      send: (caseId, p) => req("POST", `${t()}/cases/${caseId}/correspondence`, p),
      correspondence: (caseId) => req("GET", `${t()}/cases/${caseId}/correspondence`),
      shareLink: (caseId, kind, days) => req("POST", `${t()}/cases/${caseId}/share-links`, { kind, days_ttl: days }),
      checks: (status, opts) => req("GET", `${t()}/checks${qs({ status: status || "", ...(opts || {}) })}`),
      clearCheck: (checkId, remittanceRef) => req("POST", `${t()}/checks/${checkId}/clear`, { remittance_ref: remittanceRef }),
      checkFeedback: (checkId, p) => req("POST", `${t()}/checks/${checkId}/feedback`, p),
      invoices: (caseId) => req("GET", `${t()}/cases/${caseId}/invoices`),
      issueInvoice: (caseId, p) => req("POST", `${t()}/cases/${caseId}/invoices`, p),
      settleInvoice: (invId, action, ref) => req("POST", `${t()}/invoices/${invId}/settle`, { action, remittance_ref: ref }),
      receivables: () => req("GET", `${t()}/reports/receivables`),
      financial: () => req("GET", `${t()}/reports/financial`),
      timeReport: (opts) => req("GET", `${t()}/reports/time${qs(opts || {})}`),
      timeReportSend: (p) => req("POST", `${t()}/time/report/send`, p),
      timeRates: () => req("GET", `${t()}/reports/time/rates`),
      timeRateSet: (role, rate_cents_per_hour) => req("PUT", `${t()}/reports/time/rates`, { role, rate_cents_per_hour }),
      payments: (caseId, opts) => req("GET", (caseId ? `${t()}/cases/${caseId}/payments` : `${t()}/payments`) + qs(opts || {})),
      checkout: (invId) => req("POST", `${t()}/invoices/${invId}/checkout`),
      claims: (caseId) => req("GET", `${t()}/cases/${caseId}/claims`),
      importClaims: (caseId, claims) => req("POST", `${t()}/cases/${caseId}/claims`, { claims }),
      qaQueue: (caseId) => req("GET", `${t()}/qa${caseId ? `?case_id=${encodeURIComponent(caseId)}` : ""}`),
      qaGet: (id) => req("GET", `${t()}/qa/${id}`),
      qaDraftQuality: (days = 90) => req("GET", `${t()}/qa/draft-quality?days=${days}`),
      qaTemplateHealth: (days = 90) => req("GET", `${t()}/qa/template-health?days=${days}`),
      qaDecision: (id, decision, note, editedBody) => req("POST", `${t()}/qa/${id}/decision`, { decision, note, edited_body: editedBody || undefined }),
      mailJournal: (opts) => req("GET", `${t()}/correspondence${qs(opts || {})}`),
      // Payment rails (moov-io): vault-sealed accounts, ACH/wire/ICL/Metro2 files, OFAC screening
      railAccounts: () => req("GET", `${t()}/payments/accounts`),
      railAccountAdd: (body) => req("POST", `${t()}/payments/accounts`, body),
      railAccountDel: (id) => req("DELETE", `${t()}/payments/accounts/${id}`),
      railRouting: (num) => req("GET", `${t()}/payments/routing/${encodeURIComponent(num)}`),
      railAchDebits: (body) => req("POST", `${t()}/payments/ach/debits`, body),
      railAchReturns: (raw) => reqRaw("POST", `${t()}/payments/ach/returns`, raw),
      railAttachAuth: (id, raw, name) =>
        reqRaw("POST", `${t()}/payments/accounts/${id}/authorization?name=${encodeURIComponent(name)}`, raw),
      railWire: (body) => req("POST", `${t()}/payments/wire`, body),
      railIcl: () => req("POST", `${t()}/payments/icl`, {}),
      railMetro2: (body) => req("POST", `${t()}/payments/metro2`, body),
      railFiles: (kind) => req("GET", `${t()}/payments/files${qs(kind ? { kind } : {})}`),
      railFileItems: (id) => req("GET", `${t()}/payments/files/${id}/items`),
      railFileBody: (id) => req("GET", `${t()}/payments/files/${id}/file`),
      screeningStatus: () => req("GET", `${t()}/screening/status`),
      screeningCheck: (body) => req("POST", `${t()}/screening/check`, body),
      intake: (opts) => req("GET", `${t()}/intake${qs(opts || {})}`),
      createIntake: (p) => req("POST", `${t()}/intake`, p),
      intakeBulk: (p) => req("POST", `${t()}/intake/bulk`, p),
      intakeBatches: (submitter) => req("GET", `${t()}/intake/bulk${submitter ? `?submitter=${encodeURIComponent(submitter)}` : ""}`),
      intakeBatch: (id) => req("GET", `${t()}/intake/bulk/${id}`),
      intakeConverse: (message, fields, history) => req("POST", `${t()}/intake/converse`, { message, fields, history }),
      advanceIntake: (id, status, caseId) => req("POST", `${t()}/intake/${id}/advance`, { status, case_id: caseId }),
      deliverables: () => req("GET", `${t()}/deliverables`),
      submitDeliverable: (p) => req("POST", `${t()}/deliverables`, p),
      requestDeliverable: (name, contract_ref) => req("POST", `${t()}/deliverables/request`, { name, contract_ref }),
    },
    analytics: {
      payers: () => req("GET", `${t()}/analytics/payers`),
      fraudSignals: () => req("GET", `${t()}/analytics/fraud-signals`),
      networkAdequacy: () => req("GET", `${t()}/analytics/network-adequacy`),
    },
    offers: {
      submit: (caseId, p) => req("POST", `${t()}/cases/${caseId}/offers`, p),
      list: (caseId) => req("GET", `${t()}/cases/${caseId}/offers`),
      reveal: (caseId) => req("POST", `${t()}/cases/${caseId}/offers/reveal`),
      determine: (caseId, p) => req("POST", `${t()}/cases/${caseId}/determination`, p),
    },
    reviews: {
      request: (caseId, p) => req("POST", `${t()}/cases/${caseId}/reviews`, p),
      queue: (discipline, all, issue) => req("GET", `${t()}/queues/${discipline}${all || issue ? `?${all ? "all=1&" : ""}${issue ? `issue=${issue}` : ""}`.replace(/&$/, "") : ""}`),
      claim: (id) => req("POST", `${t()}/reviews/${id}/claim`),
      complete: (id, note) => req("POST", `${t()}/reviews/${id}/complete`, { note }),
    },
    party: {
      cases: () => req("GET", `${t()}/party/cases`),
      caseDetail: (id) => req("GET", `${t()}/party/cases/${id}`),
      invite: (caseId, p) => req("POST", `${t()}/cases/${caseId}/party-invites`, p),
      accounts: (caseId) => req("GET", `${t()}/cases/${caseId}/party-accounts`),
    },
    fees: {
      transfer: (p) => req("POST", `${t()}/fees/transfer`, p),
    },
    geo: {
      mapUrl: () => `${config.caseApiBase}/geo/map`,
    },
  };
})();
