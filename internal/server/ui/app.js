// KubeTective console. No framework and no build step.
// Records carry log lines and event messages from outside. They reach the page
// only as text nodes: this file never writes HTML from data.

const $ = (id) => document.getElementById(id);
const SVG = "http://www.w3.org/2000/svg";

function build(node, attrs, kids) {
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === null || v === undefined || v === false) continue;
    if (k.startsWith("on")) node.addEventListener(k.slice(2), v);
    else if (k === "css") for (const [p, x] of Object.entries(v)) node.style.setProperty(p, x);
    else node.setAttribute(k, v === true ? "" : v);
  }
  for (const kid of kids.flat(Infinity)) if (kid !== null && kid !== undefined && kid !== false) node.append(kid);
  return node;
}
const h = (tag, attrs, ...kids) => build(document.createElement(tag), attrs, kids);
const s = (tag, attrs, ...kids) => build(document.createElementNS(SVG, tag), attrs, kids);

// The token stays in this tab and is gone when the tab closes.
const TOKEN = "kubetective-token";
let login = null;
function askToken(again) {
  return login ||= new Promise((done) => {
    const box = $("login"), field = h("input", { type: "password", id: "token", autocomplete: "current-password", required: true });
    box.replaceChildren(h("form", { onsubmit: (e) => { e.preventDefault(); sessionStorage.setItem(TOKEN, field.value.trim()); box.close(); } },
      h("label", { for: "token" }, again ? "This token is wrong. Try again." : "This server needs a token."), field,
      h("p", {}, "It is the value of KUBETECTIVE_SERVER_TOKEN on the server."), h("button", { class: "act", type: "submit" }, "Log in")));
    box.oncancel = (e) => e.preventDefault();
    box.onclose = () => { login = null; done(); };
    box.showModal();
  });
}

async function ask(path, body) {
  const opt = body === undefined ? { headers: {} } : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) };
  const token = sessionStorage.getItem(TOKEN);
  if (token) opt.headers.Authorization = `Bearer ${token}`;
  let res;
  try { res = await fetch(path, opt); } catch { throw new Error("The KubeTective server does not answer. Is it still running?"); }
  if (res.status === 401) {
    if (sessionStorage.getItem(TOKEN) === token) { sessionStorage.removeItem(TOKEN); await askToken(!!token); }
    return ask(path, body);
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `The server answered ${res.status}.`);
  return data;
}

// ---------------------------------------------------------------- words

const STATUS = {
  OOMKILLED: "Out of memory", CRASHLOOPBACKOFF: "Crash loop", IMAGEPULLBACKOFF: "Image pull failure", PENDING: "Pending",
  NODEPRESSURE: "Node pressure", UNHEALTHY: "Probe failing", UPSTREAMDOWN: "Upstream down", EVICTED: "Evicted",
  MISSINGCONFIG: "Missing config", INITBLOCKED: "Init blocked", CPUTHROTTLED: "CPU throttled", NOENDPOINTS: "No endpoints",
  PVCUNBOUND: "Volume not bound", ROLLOUTHELD: "Rollout held", DRAINBLOCKED: "Drain blocked", WAITSFORRESOURCE: "Waits for a resource",
  CREATEBLOCKED: "Pods refused", NOTREADY: "Not ready", NODENOTREADY: "Node not ready", JOBFAILED: "Job failed", JOBSTUCK: "Job does not end", SUSPENDED: "Suspended",
  LBPENDING: "No external address", ROUTEBROKEN: "Broken route", STARTERROR: "Cannot start", SANDBOXFAILED: "No pod network", CERTIFICATE: "Certificate problem",
  VOLUMEATTACH: "Volume not attached", NETPOLICY: "Blocked by a network policy", TERMINATING: "Stuck in deletion", CUSTOMRULE: "Your rule",
  UNKNOWN: "Cause unknown", NODATA: "No data", INVESTIGATED: "Nothing wrong found",
};
const statusText = (t) => STATUS[t] || (t ? t.charAt(0) + t.slice(1).toLowerCase() : "Not read");
const LEVEL = { INFO: 0, WARNING: 1, HIGH: 2, CRITICAL: 3 };
const levelText = (v) => (v ? v.charAt(0) + v.slice(1).toLowerCase() : "Info");
const WHO = { workload: "Workload owner", "cluster-setup": "Cluster setup", platform: "Platform", unclear: "Unclear" };
// Nobody reads a line that is always there, so the control plane counts only when
// the platform can be the one to act.
const hiddenText = (w) => (w.not_visible || []).filter((s) => s !== "control plane" || w.side === "platform" || w.side === "unclear").join(", ");
const whoText = (w) => (w.side === "workload" && w.resource ? `Owner of ${w.resource}` : WHO[w.side] || w.side);
const ownerText = (w) => (w.owner?.length ? `${w.owner.map((o) => `${o.key} ${o.value}`).join(", ")} (${w.owner[0].from})` : "");
const pct = (x) => Math.round((x || 0) * 100) + "%";
const count = (n, one, many = one + "s") => `${n} ${n === 1 ? one : many}`;
const refText = (r) => (r.kind ? [r.kind, r.kind === "namespace" ? "" : r.namespace, r.name].filter(Boolean).join("/") : "");
const zero = (t) => !t || t.startsWith("0001-");

function splitTarget(t) {
  const p = (t || "").split("/");
  return p.length === 3 ? { kind: p[0], ns: p[1], name: p[2] } : { kind: p[0] || "", ns: "", name: p[p.length - 1] || "unknown target" };
}
function span(ms) {
  const m = Math.abs(ms) / 1000;
  if (m < 1) return "0s";
  if (m < 90) return Math.round(m) + "s";
  if (m < 5400) return Math.round(m / 60) + "m";
  if (m < 129600) return Math.round(m / 3600) + "h";
  return Math.round(m / 86400) + "d";
}
const offset = (ms) => (Math.abs(ms) < 500 ? (app.model?.r.incident.status === "INVESTIGATED" ? "at the start" : "at onset") : ms < 0 ? `${span(ms)} before` : `${span(ms)} after`);
const clock = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit" });
const day = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });

function bytes(n) {
  const u = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  while (n >= 1024 && i < 4) { n /= 1024; i++; }
  return `${n >= 100 || i === 0 ? Math.round(n) : n.toFixed(1)} ${u[i]}`;
}
function quantity(q) {
  const m = /^([\d.]+)\s*(Ki|Mi|Gi|Ti|k|M|G|T)?$/.exec(q || "");
  if (!m) return 0;
  const f = { Ki: 2 ** 10, Mi: 2 ** 20, Gi: 2 ** 30, Ti: 2 ** 40, k: 1e3, M: 1e6, G: 1e9, T: 1e12 };
  return Number(m[1]) * (f[m[2]] || 1);
}

// one line for one fact
function say(o) {
  const p = o.payload || {};
  switch (o.kind) {
    case "git.commit": return `Commit ${p.sha}: ${(p.message || "").split("\n")[0]}`;
    case "gitops.update": return `The update is ${p.state}${p.reason ? ` (${p.reason})` : ""}${p.message ? `: ${p.message}` : ""}`;
    case "gitops.state": return `${p.controller || "GitOps"} reports ${[p.health, p.sync, p.condition].filter(Boolean).join(", ") || "its state"}`;
    case "read.failed": return `${p.refused ? "May" : "Could"} not read ${p.resource}`;
    case "container.terminated": return `${p.container} ended: ${p.reason || "no reason"}, exit code ${p.exit_code}`;
    case "container.waiting": return `${p.container} waits: ${p.reason || "no reason"}${p.last_reason ? `, last ended with ${p.last_reason}` : ""}`;
    case "container.running": return `${p.container} runs${p.ready === false ? ", not ready" : ""}${p.restarts ? `, ${count(p.restarts, "restart")}` : ""}`;
    case "container.spec": {
      const l = Object.entries(p.limits || {}).map(([k, v]) => `${k} ${v}`).join(", ");
      return `${p.container} uses ${p.image}${l ? `, limit ${l}` : ", no limits"}`;
    }
    case "pod.state": return `Pod is ${p.phase || "unknown"}${p.reason ? ` (${p.reason})` : ""}${p.node ? ` on ${p.node}` : ""}`;
    case "deployment.state": return p.replicas ? `${p.available_replicas ?? 0} of ${p.replicas} replicas available` : "Its status counts no replicas";
    case "event.recorded": return `${p.reason}: ${p.message || ""}`;
    case "node.condition": return `${p.type} is ${p.status}${p.message ? `: ${p.message}` : ""}`;
    case "node.capacity": return `Node has ${p.cpu} CPU and ${p.memory} memory`;
    case "resource.owner": return `Owned by ${p.owner_kind} ${p.owner_name}`;
    case "service.state": return `${p.ready_endpoints} of ${p.total_endpoints} endpoints ready`;
    case "dependency.state": return `Calls service ${p.service} (${p.via}): ${p.exists === false ? "it does not exist" : `${p.ready_endpoints} of ${p.total_endpoints} endpoints ready`}${(p.blocked_by || []).length ? `, blocked by policy ${p.blocked_by.join(", ")}` : ""}`;
    case "network.hostdns": return `The DNS of the node does not know ${p.service || "a service"}`;
    case "network.dns": return `Policy ${(p.blocked_by || []).join(", ")} blocks DNS`;
    case "route.state": {
      const to = (p.backends || []).map((b) => `${b.service}${b.port ? `:${b.port}` : ""}${b.exists === false ? " (does not exist)" : b.port_exists === false ? " (no such port)" : ""}`).join(", ");
      return `Leads to ${to || "nothing"}${p.class ? `, class ${p.class}${p.class_exists === false ? " (does not exist)" : ""}` : ""}`;
    }
    case "gateway.state": return `Gateway of class ${p.class}${(p.conditions || []).length ? `: ${p.conditions.map((c) => `${c.type} is ${c.status}`).join(", ")}` : " works"}`;
    case "webhook.state": return `Webhook ${p.webhook} ${p.problem ? "cannot answer" : "looks fine"}`;
    case "certificate.state": return `Certificate is ${p.ready ? "ready" : "not ready"}${p.not_after ? `, valid until ${p.not_after}` : ""}`;
    case "dependency.dependent": return `Called by ${p.dependent}`;
    case "pvc.state": return `Claim is ${p.phase}, asks for ${p.requested}`;
    case "hpa.state": return `${p.current_replicas} replicas, maximum ${p.max_replicas}`;
    case "metric.series": return `${p.metric}: ${p.unit === "bytes" ? `${bytes(p.first)} to ${bytes(p.last)}, peak ${bytes(p.max)}` : `${p.first} to ${p.last}`}`;
    case "log.snippet": return `${count(p.line_count || 0, "log line")} from ${p.container}`;
    default: return o.kind;
  }
}

const CHANGES = new Set(["git.commit", "gitops.state", "deployment.state"]);
const BAD_EVENTS = /^(Unhealthy|BackOff|Failed|OOMKilling|Evicted|FailedMount|FailedScheduling|FailedBinding|FailedCreatePodSandBox|FailedToCreatePodSandBox)$/;
function roleOf(o) {
  const p = o.payload || {};
  // The state of the workload counts, if the tool gives it. The app holds more than that.
  const health = p.workload_health || p.health;
  if (o.kind === "gitops.update") return ["failed", "waiting"].includes(p.state) ? "broke" : "changed";
  if (o.kind === "gitops.state") return !p.context && (health === "Degraded" || health === "Missing" || health === "Failed") ? "broke" : "changed";
  if (CHANGES.has(o.kind)) return "changed";
  switch (o.kind) {
    case "container.terminated": return p.reason === "Completed" ? "" : "broke";
    case "container.running": return p.ready === false ? "broke" : "";
    case "container.waiting": return /^(|ContainerCreating|PodInitializing|Pending)$/.test(p.reason || "") ? "" : "broke";
    case "event.recorded": return p.reason === "ScalingReplicaSet" ? "changed" : BAD_EVENTS.test(p.reason) || p.type === "Warning" ? "broke" : "";
    case "node.condition": return p.status === "True" && p.type !== "Ready" ? "broke" : "";
    case "pod.state": return p.phase === "Failed" ? "broke" : "";
    case "network.dns": case "network.hostdns": return "broke";
    case "route.state": return (p.backends || []).some((b) => b.exists === false || b.port_exists === false) || (p.class_exists === false && !p.has_address) ? "broke" : "";
    case "gateway.state": return (p.conditions || []).length ? "broke" : "";
    case "certificate.state": return p.ready ? "" : "broke";
    case "webhook.state": return p.problem ? "broke" : "";
    case "service.state": case "dependency.state": return (p.blocked_by || []).length || p.ready_endpoints === 0 || p.exists === false ? "broke" : "";
    case "hpa.state": return p.at_max ? "broke" : "";
    case "pvc.state": return p.phase === "Pending" ? "broke" : "";
    default: return "";
  }
}

// ---------------------------------------------------------------- small parts

function sevIcon(level) {
  const on = LEVEL[level] ?? 0;
  return s("svg", { class: "sev", viewBox: "0 0 14 12", "data-level": level || "INFO", role: "img", "aria-label": `Severity ${levelText(level)}` },
    [0, 1, 2].map((i) => s("rect", { x: i * 5, y: 8 - i * 4, width: 4, height: 4 + i * 4, class: i < Math.max(on, on === 0 ? 1 : 0) ? "on" : null })));
}
function toast(text) {
  document.querySelector(".toast")?.remove();
  const t = h("p", { class: "toast", role: "status" }, text);
  (document.querySelector("dialog[open]") || document.body).append(t);
  setTimeout(() => t.remove(), 2200);
}
async function copy(text, what) {
  try { await navigator.clipboard.writeText(text); toast(`${what} copied`); } catch { toast("The browser did not allow copying"); }
}
const command = (text) => h("div", { class: "cmd" }, h("code", {}, text), h("button", { class: "act", type: "button", onclick: () => copy(text, "Command") }, "Copy"));
const note = (title, ...body) => h("div", { class: "note" }, h("h2", {}, title), body);

// ---------------------------------------------------------------- state

const app = { server: {}, rows: [], total: 0, sift: "all", find: "", id: "", view: "", report: null, model: null, pick: null, redraw: [] };

// The model numbers the evidence. Cause 2, line 3 is "2.3" everywhere.
function digest(report) {
  const r = report.result;
  const obs = new Map((r.observations || []).map((o) => [o.id, o]));
  const evidence = new Map((r.evidence || []).map((e) => [e.id, e]));
  const lines = [], byFact = new Map();
  const causes = (r.hypotheses || []).map((hyp, i) => {
    const entries = (hyp.score?.lines || []).map((l, j) => {
      const e = evidence.get(l.evidence_id);
      const line = { cite: `${i + 1}.${j + 1}`, label: l.label, delta: l.delta, facts: (e?.facts || []).filter((f) => obs.has(f)), cause: i };
      for (const f of line.facts) byFact.set(f, [...(byFact.get(f) || []), line.cite]);
      lines.push(line);
      return line;
    });
    return { ...hyp, n: i + 1, entries };
  });
  for (const c of causes) {
    if (causes.filter((x) => x.claim === c.claim).length < 2) continue;
    const where = c.entries.flatMap((e) => e.facts).map((f) => obs.get(f).resource).find((x) => x.kind === "pod");
    if (where) c.on = where.name;
  }
  const top = causes.find((c) => c.status !== "ruled-out") || null;
  const events = (r.timeline || []).map((t) => ({ o: t.observation, at: Date.parse(t.observation.timestamp), off: t.offset / 1e6 }));
  const zeroAt = events.find((e) => e.off === 0);
  return { r, obs, causes, top, lines, byFact, events, onset: zeroAt ? zeroAt.at : null };
}

const pickedFacts = () => {
  const { pick, model } = app;
  if (!pick) return new Set();
  if (pick.cite) return new Set(model.lines.find((l) => l.cite === pick.cite)?.facts || []);
  return new Set(pick.facts);
};
function choose(pick, { scroll = false, keepUrl = false } = {}) {
  app.pick = pick;
  if (!keepUrl) history.replaceState(null, "", location.pathname + (pick?.cite ? `#${pick.cite}` : ""));
  $("lens").hidden = false;
  paint();
  drawLens();
  if (scroll && pick?.cite) document.querySelector(`.entry[data-cite="${pick.cite}"]`)?.scrollIntoView({ block: "nearest" });
}
const chooseFacts = (facts) => {
  const cites = facts.length === 1 ? app.model.byFact.get(facts[0]) : null;
  choose({ facts, cites });
};
// paint shows the selection in every view of the same facts
function paint() {
  const facts = pickedFacts(), cite = app.pick?.cite;
  const cites = new Set(cite ? [cite] : [...facts].flatMap((f) => app.model.byFact.get(f) || []));
  const set = (n, on) => n.toggleAttribute("data-on", on);
  document.querySelectorAll("[data-facts]").forEach((n) => set(n, n.dataset.facts.split(" ").some((f) => facts.has(f))));
  document.querySelectorAll(".case [data-cite]").forEach((n) => {
    const on = cites.has(n.dataset.cite);
    if (n.classList.contains("entry")) n.setAttribute("aria-pressed", String(on));
    else set(n, on);
  });
}
const citeTag = (c) => h("button", { class: "cite", type: "button", "data-cite": c, "aria-label": `Evidence ${c}`, onclick: (e) => { e.stopPropagation(); choose({ cite: c }, { scroll: true }); } }, c);
const citeTags = (ids) => { const all = [...new Set(ids.flatMap((f) => app.model.byFact.get(f) || []))]; return all.length ? h("span", { class: "cites" }, all.map(citeTag)) : null; };

// ---------------------------------------------------------------- queue

function visibleRows() {
  const q = app.find.trim().toLowerCase();
  return app.rows.filter((r) => {
    if (app.sift === "open" && r.resolved) return false;
    if (app.sift === "unknown" && r.cause && r.status !== "UNKNOWN") return false;
    return !q || [r.target, r.cause, r.status, statusText(r.status), r.id].join(" ").toLowerCase().includes(q);
  });
}
function drawQueue() {
  const list = h("div", { id: "rows" });
  const sift = (key, text) => h("button", { type: "button", "aria-pressed": String(app.sift === key), onclick: () => { app.sift = key; drawQueue(); } }, text);
  const field = h("input", { class: "field", id: "queue-find", type: "search", placeholder: "Filter by name, cause or status", "aria-label": "Filter incidents", value: app.find, oninput: (e) => { app.find = e.target.value; fillRows(list); } });
  $("queue").replaceChildren(h("div", { class: "queue-head" }, field, h("div", { class: "sift" }, sift("all", "All"), sift("open", "No fix noted"), sift("unknown", "Unknown cause"))), list);
  fillRows(list);
}
function fillRows(list) {
  const rows = visibleRows();
  if (!rows.length) {
    list.replaceChildren(h("p", { class: "wait" }, app.rows.length ? "No incident matches this filter." : "No incidents recorded yet."));
    return;
  }
  list.replaceChildren(...rows.map((r) => {
    const t = splitTarget(r.target);
    const age = r.created ? span(Date.now() - Date.parse(r.created)) : "";
    return h("a", { class: "row", href: `/incidents/${encodeURIComponent(r.id)}`, "data-nav": true, "aria-current": r.id === app.id ? "true" : null },
      sevIcon(r.severity),
      h("span", { class: "row-name" }, t.name, h("span", {}, `${t.kind === "deployment" ? "" : `${t.kind} `}${t.ns ? `in ${t.ns}` : ""}${r.resolved ? ", fix noted" : ""}`)),
      h("span", { class: "row-age", title: r.created ? clock.format(new Date(r.created)) : null }, age),
      h("span", { class: "row-cause" }, h("b", {}, r.error ? "Cannot be read" : statusText(r.status)), r.error ? `. ${r.error}` : r.cause ? `. ${r.cause}` : ""));
  }), app.total > app.rows.length ? h("p", { class: "wait" }, `The newest ${app.rows.length} of ${app.total}. Older ones: kubetective incidents list`) : "");
  list.querySelector("[aria-current]")?.scrollIntoView({ block: "nearest" });
}

// ---------------------------------------------------------------- case

function part(title, sub, body, action) {
  return h("section", { class: "part", "aria-label": title }, h("header", {}, h("h2", {}, title), sub && h("p", {}, sub), action), body);
}

function drawCase() {
  const { report, model } = app, { r, top, causes } = model, inc = r.incident;
  const t = splitTarget(refText(inc.target));
  const same = causes.filter((c) => c !== top && c.claim === top?.claim), second = causes.find((c) => c !== top && c.claim !== top?.claim && c.status !== "ruled-out");
  const live = app.server.live;
  app.redraw = [];

  let verdict, because;
  if (top) {
    verdict = top.claim;
    const m = Math.round(top.score.margin);
    because = [h("b", {}, `${m} points from ${count(top.entries.length, "piece")} of evidence. `),
      same.length ? `${count(same.length, "more pod")} with the same cause. ` : "",
      second ? `The next explanation, "${second.claim.split(":")[0]}", has ${Math.round(second.score.margin)}.` : causes.length > 1 + same.length ? "The other explanations were ruled out." : "No other explanation matched.",
      top.category === "config-regression" && /commit/i.test(top.claim) ? " A commit is matched by time and by what it changed, which is not proof. Read its diff before you roll back." : ""];
  } else if (inc.status === "UNKNOWN") {
    verdict = "Something is broken, and no rule explains it";
    because = (inc.unexplained || []).join(". ") + ".";
  } else if (inc.status === "NODATA") {
    const gone = (r.evidence_gaps || []).find((g) => g.category === "not-found");
    verdict = gone ? gone.description : "The cluster could not be read";
    because = gone ? "Check the name and the namespace." : "This says nothing about the health of the workload. The missing evidence is listed below.";
  } else {
    verdict = "Nothing wrong was found";
    because = inc.note ? `${inc.note}.` : "No rule matched, and nothing in the record looks broken.";
  }

  const cell = (k, v, title) => h("div", { title }, h("dt", {}, k), h("dd", {}, v));
  const head = h("header", { class: "case-head" },
    h("div", { class: "case-top" },
      h("a", { class: "act back", href: "/", "data-nav": true }, "All incidents"),
      sevIcon(inc.severity), h("strong", { "data-tone": inc.severity }, statusText(inc.status)),
      h("span", {}, `${t.kind} `, h("strong", {}, t.name), t.ns && ` in ${t.ns}`), h("span", { class: "grow" }),
      live && h("button", { class: "act", type: "button", onclick: (e) => investigate(refText(inc.target), e.currentTarget) }, "Investigate again")),
    h("h1", { class: "verdict" }, verdict),
    r.who && h("p", { class: "because" }, h("b", {}, `Who acts: ${whoText(r.who)}. `), r.who.reason,
      ownerText(r.who) && ` Owner information: ${ownerText(r.who)}.`, hiddenText(r.who) && ` Not visible: ${hiddenText(r.who)}.`),
    h("p", { class: "because" }, because),
    h("dl", { class: "facts-line" },
      cell("Severity", h("span", { "data-tone": inc.severity }, levelText(inc.severity))),
      cell("Score", top ? pct(top.score.score) : "None", "The points of the best explanation on a 0 to 100 scale. Not a probability."),
      model.onset !== null && inc.status !== "INVESTIGATED" && cell("Onset", clock.format(new Date(model.onset)), "Where the engine places the start of the incident"),
      cell("Facts read", String(r.observations?.length || 0)),
      cell("Sources", [...new Set(r.meta.sources_hit || [])].join(", ") || "None"),
      report.created && cell("Recorded", day.format(new Date(report.created))),
      report.cluster_id && cell("Cluster", report.cluster_id.slice(0, 12), report.cluster_id)));

  const moved = report.recorded_cause && top && report.recorded_cause !== top.claim;
  $("case").replaceChildren(...[
    head,
    report.resolution && h("p", { class: "because" }, h("b", {}, "Fix noted: "), report.resolution.note, zero(report.resolution.at) ? "" : ` (${day.format(new Date(report.resolution.at))})`),
    !report.resolution && report.tried && h("p", { class: "because" }, h("b", {}, "Tried: "), report.tried.note, zero(report.tried.at) ? "" : ` (${day.format(new Date(report.tried.at))})`),
    moved && h("p", { class: "because" }, h("b", {}, "Different from the recorded verdict. "), `Version ${report.recorded_engine} said: ${report.recorded_cause}`),
    drawTime(), drawCauses(), drawMap(), h("div", { class: "pair" }, drawSteps(), drawAround()), drawChanges(), drawFacts(),
  ].filter(Boolean));
  app.redraw.forEach((f) => f());
  paint();
}

// ---- time

const LANE = { commit: 0, application: 1, deployment: 2, statefulset: 2, daemonset: 2, cronjob: 2, job: 3, namespace: 0, hpa: 3, replicaset: 4, pod: 5, service: 6, ingress: 6, httproute: 6, gateway: 6, certificate: 7, pvc: 7, node: 8 };
const laneOf = (o) => (o.kind === "git.commit" ? { key: "commit", kind: "commit", name: "Commits" } : { key: refText(o.resource), kind: o.resource.kind, name: o.resource.name });

function niceStep(ms) {
  const m = 60e3, steps = [1e3, 5e3, 15e3, 30e3, m, 2 * m, 5 * m, 10 * m, 15 * m, 30 * m, 60 * m, 120 * m, 360 * m, 720 * m, 1440 * m, 2880 * m, 10080 * m];
  return steps.find((x) => ms / x <= 7) || Math.ceil(ms / 7 / (10080 * m)) * 10080 * m;
}
function drawTime() {
  const { events, byFact, onset } = app.model;
  if (!events.length || onset === null) return null;
  const calm = app.model.r.incident.status === "INVESTIGATED";
  // The axis starts at the first cited fact or change of the last two hours. A
  // node condition from last week would flatten everything that matters.
  const near = events.filter((e) => e.at >= onset - 72e5 && (byFact.has(e.o.id) || roleOf(e.o)));
  let from = Math.min(onset, ...near.map((e) => e.at)), to = Math.max(onset, ...events.map((e) => e.at));
  const pad = Math.max((to - from) * 0.06, 15e3);
  from -= pad; to += pad;
  const shown = events.filter((e) => e.at >= from), before = events.length - shown.length;
  const lanes = new Map();
  for (const e of shown) {
    const l = laneOf(e.o);
    if (!lanes.has(l.key)) lanes.set(l.key, { ...l, events: [] });
    lanes.get(l.key).events.push(e);
  }
  const weight = (l) => l.events.some((e) => byFact.has(e.o.id)) ? 0 : 1;
  let list = [...lanes.values()];
  const hidden = Math.max(0, list.length - 9);
  list = list.sort((a, b) => weight(a) - weight(b)).slice(0, 9).sort((a, b) => (LANE[a.kind] ?? 9) - (LANE[b.kind] ?? 9) || a.name.localeCompare(b.name));

  const box = h("div", {});
  const render = () => {
    const W = Math.max(box.clientWidth, 320), small = W < 560, L = small ? 104 : 178, R = 18, top = 26, H = 30;
    const x = (at) => L + ((at - from) / (to - from)) * (W - L - R);
    const height = top + list.length * H + 6;
    const svg = s("svg", { viewBox: `0 0 ${W} ${height}`, height, role: "group", "aria-label": "Facts over time, relative to the onset" });
    const step = niceStep(to - from);
    for (let k = Math.ceil((from - onset) / step); onset + k * step <= to; k++) {
      const px = x(onset + k * step);
      if (k !== 0) svg.append(s("line", { class: "grid", x1: px, x2: px, y1: top, y2: height }));
      if (k !== 0 && (x(onset) > W - 80 ? px < x(onset) - 90 || px > x(onset) + 20 : Math.abs(px - x(onset)) > 56)) svg.append(s("text", { x: px, y: 16, "text-anchor": "middle" }, (k < 0 ? "−" : "+") + span(k * step)));
    }
    const chars = small ? 15 : 25;
    list.forEach((lane, i) => {
      const y = top + i * H;
      svg.append(s("line", { class: "lane", x1: 0, x2: W, y1: y, y2: y }));
      const full = list.some((l) => l !== lane && l.name === lane.name) ? `${lane.name}, ${lane.kind}` : lane.name;
      const n = full.length > chars ? full.slice(0, chars - 1) + "…" : full;
      svg.append(s("text", { class: "lane-name", x: 12, y: y + 19 }, n, s("title", {}, lane.kind === "commit" ? "Commits that touched the workload" : `${lane.kind} ${lane.name}`)));
    });
    const ox = x(onset), end = ox > W - 80;
    svg.append(s("line", { class: "onset", x1: ox, x2: ox, y1: 20, y2: height }), s("text", { class: "onset-name", x: ox, y: 16, "text-anchor": end ? "end" : ox < L + 30 ? "start" : "middle" }, calm ? "Record starts" : "Onset"));
    list.forEach((lane, i) => {
      const y = top + i * H + H / 2;
      const groups = [];
      for (const e of lane.events) {
        const px = x(e.at), role = roleOf(e.o), last = groups.findLast((g) => g.role === role);
        if (last && px - last.x < 13) last.events.push(e); else groups.push({ x: px, role, events: [e] });
      }
      groups.sort((a, b) => a.x - b.x || (a.role > b.role ? 1 : -1));
      groups.forEach((g, k) => { if (k && g.x - groups[k - 1].x < 14) g.x = groups[k - 1].x + 14; });
      const over = groups.length ? groups[groups.length - 1].x - (W - 8) : 0;
      if (over > 0) groups.forEach((g) => { g.x -= over; });
      groups.forEach((g, k) => {
        const ids = g.events.map((e) => e.o.id), cites = [...new Set(ids.flatMap((f) => byFact.get(f) || []))];
        const room = (k + 1 < groups.length ? groups[k + 1].x : W) - g.x - 14;
        const num = cites.length ? cites[0] + (cites.length > 1 ? ` +${cites.length - 1}` : "") : "";
        const label = `${g.events.map((e) => say(e.o)).slice(0, 4).join("\n")}${g.events.length > 4 ? `\nand ${g.events.length - 4} more` : ""}\n${offset(g.events[0].off)}`;
        const go = () => (cites.length === 1 ? choose({ cite: cites[0] }, { scroll: true }) : chooseFacts(ids));
        const shape = g.role === "changed" ? s("path", { class: "body", d: `M${g.x} ${y - 6}l6 6l-6 6l-6-6z` })
          : g.role === "broke" ? s("rect", { class: "body", x: g.x - 4.5, y: y - 4.5, width: 9, height: 9 })
          : s("circle", { class: "body", cx: g.x, cy: y, r: 3 });
        svg.append(s("g", { class: "markpt", "data-role": g.role || null, "data-cited": cites.length > 0, "data-facts": ids.join(" "), tabindex: 0, role: "button", "aria-label": label, onclick: go, onkeydown: (ev) => { if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); go(); } } },
          s("title", {}, label), s("rect", { x: g.x - 9, y: y - 12, width: 18, height: 24, fill: "transparent" }), shape,
          s("rect", { class: "ring", x: g.x - 9, y: y - 9, width: 18, height: 18 }),
          num && room > num.length * 6 ? s("text", { class: "num", x: g.x + 12, y: y + 4 }, num) : null));
      });
    });
    box.replaceChildren(svg);
    paint();
  };
  app.redraw.push(render);
  const key = (role, text) => h("span", {}, h("i", { class: "dot", "data-role": role || null }), text);
  return part("What happened when", null, h("div", { class: "time quiet" }, box, h("div", { class: "legend" },
    key("changed", "Changed"), key("broke", "Broke"), key("", "Other facts"),
    before > 0 && h("span", { class: "grow" }, `${count(before, "older fact")} not on this axis`),
    hidden > 0 && h("span", {}, `${count(hidden, "more resource")} below`))));
}

// ---- causes

function drawCauses() {
  const { causes } = app.model;
  if (!causes.length) return null;
  const sum = (c, sign) => c.entries.filter((e) => Math.sign(e.delta) === sign).reduce((a, e) => a + Math.abs(e.delta), 0);
  const scale = Math.max(100, ...causes.map((c) => sum(c, 1)));
  return part("Why", causes.length > 1 ? "Every explanation that matched, on one scale" : "The only explanation that matched",
    causes.map((c) => {
      let at = 0;
      const plus = c.entries.filter((e) => e.delta > 0).map((e) => { const l = at; at += e.delta; return h("i", { "data-cite": e.cite, title: `${e.cite} ${e.label}`, css: { left: `${(l / scale) * 100}%`, width: `${(e.delta / scale) * 100}%` } }); });
      let back = at;
      const minus = c.entries.filter((e) => e.delta < 0).map((e) => { back += e.delta; return h("i", { class: "minus", "data-cite": e.cite, title: `${e.cite} ${e.label}`, css: { left: `${(Math.max(back, 0) / scale) * 100}%`, width: `${(Math.min(-e.delta, at) / scale) * 100}%` } }); });
      const out = c.status === "ruled-out", gap = c.score.gap_penalty;
      return h("article", { class: `cause${out ? " out" : ""}` },
        h("div", { class: "cause-head" }, h("span", { class: "cause-n" }, c.n), h("h3", { class: "cause-claim" }, c.claim, c.on && h("span", { class: "cause-on" }, `on ${c.on}`)),
          h("p", { class: "cause-score" }, h("b", {}, Math.round(c.score.margin)), h("span", {}, ` points, ${out ? "ruled out" : pct(c.score.score)}`)),
          h("div", { class: "tally", "aria-hidden": "true" }, plus, minus, h("em", { css: { left: `${(Math.max(c.score.margin, 0) / scale) * 100}%` } }))),
        h("ol", { class: "ledger" }, c.entries.map((e) => h("li", {}, h("button", { class: `entry${e.delta < 0 ? " against" : ""}`, type: "button", "data-cite": e.cite, "aria-pressed": "false", onclick: () => choose({ cite: e.cite }) },
          h("span", { class: "cite" }, e.cite), h("span", { class: "entry-text" }, e.label.replace(/^contradicting: /, "Against: ")),
          h("span", { class: "entry-facts" }, count(e.facts.length, "fact")), h("span", { class: "entry-pts" }, (e.delta < 0 ? "−" : "+") + Math.abs(Math.round(e.delta))))))),
        gap ? h("p", { class: "origin" }, `${Math.abs(Math.round(gap))} points taken off for missing evidence`) : null);
    }));
}

// ---- resource map

const COLUMN = { commit: 0, application: 0, deployment: 1, statefulset: 1, daemonset: 1, cronjob: 1, job: 2, namespace: 0, hpa: 0, replicaset: 2, pod: 3, service: 4, pvc: 4, ingress: 5, httproute: 5, gateway: 5, certificate: 5, node: 5 };
const columnOf = (n) => (COLUMN[n.kind] ?? 4) + (n.depth ? 0.5 : 0);
const LINK = { OWNS: "owns", RUNS_ON: "runs on", DEPENDS_ON: "calls", SELECTS: "selects", MOUNTS: "mounts", CHANGED: "changed", WAITS: "waits for", ROUTES_TO: "routes to", CONFIGURED_BY: "configured by" };
function drawMap() {
  const { r, obs, byFact } = app.model, g = r.graph;
  if (!g || !(g.nodes || []).length) return null;
  const nodes = new Map(), links = [];
  const add = (ref) => { const k = refText(ref); if (!nodes.has(k)) nodes.set(k, { ...ref, key: k, facts: [] }); return nodes.get(k); };
  g.nodes.forEach(add);
  for (const e of g.edges || []) if (LINK[e.kind]) { add(e.from); add(e.to); links.push({ from: refText(e.from), to: refText(e.to), kind: e.kind }); }
  for (const o of obs.values()) {
    if (o.kind === "git.commit") {
      if (!byFact.has(o.id)) continue;
      const c = add({ kind: "commit", name: o.payload.sha });
      c.facts.push(o.id);
      const w = [...nodes.values()].find((n) => n.key === refText(o.resource));
      if (w) links.push({ from: c.key, to: w.key, kind: "CHANGED" });
    } else nodes.get(refText(o.resource))?.facts.push(o.id);
    // what a pod says about a service it calls belongs to that service too
    if (o.kind === "dependency.state") {
      const svc = add({ kind: "service", namespace: o.payload.namespace || o.resource.namespace, name: o.payload.service });
      if (!svc.facts.length) links.push({ from: refText(o.resource), to: svc.key, kind: "DEPENDS_ON" });
      svc.facts.push(o.id);
      if (o.payload.root_service && o.payload.root_service !== o.payload.service) {
        const root = add({ kind: "service", namespace: svc.namespace, name: o.payload.root_service });
        root.facts.push(o.id); root.depth = 1;
        links.push({ from: svc.key, to: root.key, kind: "WAITS" });
      }
    }
  }
  const linked = new Set(links.flatMap((l) => [l.from, l.to])), target = refText(r.incident.target);
  const all = [...nodes.values()].filter((n) => linked.has(n.key) || n.key === target || n.facts.some((f) => byFact.has(f)));
  if (all.length < 2) return null;
  const H = 42, GX = 48, GY = 12, M = 10, tall = {};
  const roleFor = (n) => { const roles = n.facts.map((f) => roleOf(obs.get(f))); return roles.includes("broke") ? "broke" : roles.includes("changed") ? "changed" : null; };
  // The chain of failure matters more than a node with nothing wrong on it.
  const spread = () => [...new Set(all.map((n) => columnOf(n)))].sort((a, b) => a - b);
  let idle = 0;
  if (spread().length > 5) for (let i = all.length - 1; i >= 0; i--) if (all[i].kind === "node" && !roleFor(all[i])) { all.splice(i, 1); idle++; }
  const cols = spread();
  const rank = (n) => (n.key === target ? 0 : roleFor(n) ? 1 : 2);
  all.sort((a, b) => rank(a) - rank(b));
  const LIMIT = 7;
  let cut = 0;
  const kept = all.filter((n) => { const c = cols.indexOf(columnOf(n)); tall[c] = (tall[c] || 0) + 1; if (tall[c] > LIMIT) { cut++; return false; } n.c = c; n.i = tall[c] - 1; return true; });
  const most = Math.max(...kept.map((n) => n.i + 1));
  const box = h("div", { class: "map" });
  const render = () => {
  const far = (l) => { const a = kept.find((n) => n.key === l.from), b = kept.find((n) => n.key === l.to); return a && b && Math.abs(a.c - b.c) > 1; };
  const base = M * 2 + most * (H + GY) - GY, height = base + (links.some(far) ? 14 : 0), W = Math.min(190, Math.max(102, (box.clientWidth - M * 2 - (cols.length - 1) * GX) / cols.length)), width = M * 2 + cols.length * (W + GX) - GX;
  for (const n of kept) {
    const inCol = Math.min(tall[n.c], LIMIT);
    n.x = M + n.c * (W + GX); n.y = M + n.i * (H + GY) + ((most - inCol) * (H + GY)) / 2;
  }
  const at = new Map(kept.map((n) => [n.key, n]));
  const svg = s("svg", { width, height, viewBox: `0 0 ${width} ${height}`, role: "group", "aria-label": "Resources and how they relate" });
  const drawn = new Set();
  for (const l of links) {
    const a = at.get(l.from), b = at.get(l.to), id = `${l.from}>${l.to}`;
    if (!a || !b || a === b || drawn.has(id)) continue;
    drawn.add(id);
    const [p, q] = a.x <= b.x ? [a, b] : [b, a], x1 = p.x + W, x2 = q.x, y1 = p.y + H / 2, y2 = q.y + H / 2, mid = x1 + 7;
    // a link that skips a column runs below the boxes, so it never seems to touch them
    const d = p.c === q.c ? `M${p.x + W / 2} ${p.y + H}V${q.y}` : q.c - p.c > 1 ? `M${x1} ${y1 + 8}H${mid}V${base}H${x2 - 7}V${y2 + 8}H${x2}` : `M${x1} ${y1}H${mid}V${y2}H${x2}`;
    svg.append(s("path", { class: "link", "data-kind": l.kind, d }));
    if (q.c - p.c > 1) svg.append(s("text", { x: x2 - 11, y: base - 4, "text-anchor": "end" }, LINK[l.kind]));
    if (Math.abs(q.c - p.c) === 1) svg.append(s("text", { x: x2 - 4, y: y2 - 5, "text-anchor": "end" }, LINK[l.kind]));
  }
  const cutText = (t, n) => (t.length > n ? t.slice(0, Math.ceil(n * 0.6) - 1) + "…" + t.slice(-Math.floor(n * 0.4)) : t);
  for (const n of kept) {
    const go = () => { if (n.facts.length) chooseFacts(n.facts); };
    svg.append(s("g", { class: "thing", "data-role": roleFor(n), "data-target": n.key === target, "data-facts": n.facts.join(" "), tabindex: 0, role: "button", "aria-label": `${n.kind} ${n.name}, ${count(n.facts.length, "fact")}`, onclick: go, onkeydown: (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); go(); } } },
      s("title", {}, `${n.kind} ${n.name}`), s("rect", { class: "box", x: n.x, y: n.y, width: W, height: H, rx: 2 }), s("rect", { class: "edge-mark", x: n.x, y: n.y, width: 3, height: H, fill: "none" }),
      s("text", { x: n.x + 12, y: n.y + 16 }, n.key === target && W > 130 ? `${n.kind}, investigated` : n.kind), s("text", { class: "title", x: n.x + 12, y: n.y + 32 }, cutText(n.name, Math.floor((W - 18) / 6.6)))));
  }
  box.replaceChildren(svg);
  paint();
  };
  app.redraw.push(render);
  const more = cut || g.bounds?.truncated;
  return part("How the resources relate", more || idle ? idle && !more ? `${count(idle, "node")} without a problem not shown` : `${cut ? count(cut, "resource") + " left out" : "The graph was cut at its size limit"}` : null, box);
}

// ---- next steps, surroundings

function drawSteps() {
  const { report, model } = app, recs = model.r.recommendations || [], acts = report.actions || [];
  const cites = (ids) => { const all = model.lines.filter((l) => (ids || []).some((id) => (model.r.hypotheses[l.cause].score.lines[Number(l.cite.split(".")[1]) - 1] || {}).evidence_id === id)); return h("span", { class: "cites" }, all.map((l) => citeTag(l.cite))); };
  const body = [
    ...recs.map((x) => h("div", { class: "step" }, h("p", {}, h("strong", {}, x.action.charAt(0).toUpperCase() + x.action.slice(1))), h("p", { class: "why" }, `${levelText(x.risk)} risk. ${x.reason.charAt(0).toUpperCase() + x.reason.slice(1)}. `, cites(x.evidence)))),
    ...acts.map((a) => h("div", { class: "step" }, h("p", { class: "why" }, a.type === "rollback" ? "Preview the rollback. This command changes nothing:" : "Preview the restart. This command changes nothing:"), command(a.dry_run), a.warning && h("p", { class: "why" }, a.warning + "."))),
  ];
  if (model.r.check) body.push(h("div", { class: "step" }, h("p", { class: "why" }, "See whether it worked. This command only reads:"), command(model.r.check)));
  return part("What to do", null, body.length ? body : h("p", { class: "because" }, model.top ? "There is no standard step for this cause." : model.r.incident.status === "INVESTIGATED" ? "Nothing. If you still see a problem, investigate again with a longer time window: --since 6h" : "Without a cause there is no safe step to suggest. Start with the facts marked as broken."));
}

function drawAround() {
  const { r } = app.model, seen = r.seen_before || [], deps = r.dependents || [], gaps = r.evidence_gaps || [], blocks = [];
  if (seen.length) blocks.push(part("Seen before", null, seen.map((p) => h("div", { class: "step" },
    h("p", {}, h("a", { href: `/incidents/${encodeURIComponent(p.id)}`, "data-nav": true }, p.cause)),
    h("p", { class: "why" }, `${zero(p.at) ? "" : day.format(new Date(p.at)) + ", "}${p.same_workload ? "same workload" : splitTarget(p.target).name}. ${p.resolution ? `Fixed by: ${p.resolution.note}` : p.tried ? `Tried: ${p.tried.note}. ${p.same_workload ? "It came back." : "Not known to have helped."}` : "No fix noted."}`)))));
  if (deps.length) blocks.push(part("Who calls this", `${deps.filter((d) => d.failing).length} of ${deps.length} failing too`, h("table", {}, h("tbody", {}, deps.map((d) => h("tr", {}, h("td", {}, h("i", { class: "dot", "data-role": d.failing ? "broke" : null }), d.workload), h("td", { class: "who" }, `through service ${d.service}`)))))));
  if (gaps.length) blocks.push(part("Evidence that is missing", "Each gap can hide a cause", gaps.map((g) => h("div", { class: "step" }, h("p", {}, g.description), g.expected && h("p", { class: "why" }, `Expected: ${g.expected}`)))));
  const mem = memoryMeter();
  if (mem) blocks.push(mem);
  if (!seen.length && app.model.top && !app.report.resolution && !app.server.demo) blocks.push(part("After the fix", null, [h("p", { class: "because" }, "Note what worked. The next report with this cause will show it."), command(`kubetective incidents resolve ${app.report.id} "what fixed it"`)]));
  return blocks.length ? h("div", {}, blocks) : null;
}
function memoryMeter() {
  const { obs } = app.model, all = [...obs.values()];
  const m = all.find((o) => o.kind === "metric.series" && o.payload.unit === "bytes");
  if (!m) return null;
  const spec = all.find((o) => o.kind === "container.spec" && o.resource.name === m.resource.name && o.payload.limits?.memory);
  const limit = quantity(spec?.payload.limits.memory), p = m.payload, max = Math.max(p.max, limit) * 1.12, x = (v) => (v / max) * 600;
  return part("Memory", `${count(p.count, "sample")}, lowest to highest`, h("div", { class: "meter" }, s("svg", { viewBox: "0 0 600 44", role: "img", "aria-label": `Memory between ${bytes(p.min)} and ${bytes(p.max)}${limit ? `, limit ${bytes(limit)}` : ""}` },
    s("rect", { x: 0, y: 18, width: 600, height: 10, fill: "var(--floor)" }), s("rect", { x: x(p.min), y: 18, width: Math.max(x(p.max) - x(p.min), 2), height: 10, fill: limit && p.max >= limit ? "var(--high)" : "var(--dim)" }),
    limit ? s("line", { x1: x(limit), x2: x(limit), y1: 12, y2: 34, stroke: "var(--text)", "stroke-width": 2 }) : null,
    limit ? s("text", { x: x(limit), y: 9, "text-anchor": "middle" }, `limit ${bytes(limit)}`) : null,
    s("text", { x: x(p.min), y: 42 }, bytes(p.min)), s("text", { x: x(p.max), y: 42, "text-anchor": "end" }, bytes(p.max)))));
}

// ---- changes and facts

function factFor(c) {
  const at = Date.parse(c.timestamp), key = refText(c.resource);
  return [...app.model.obs.values()].filter((o) => Math.abs(Date.parse(o.timestamp) - at) < 1000 && (refText(o.resource) === key) && (o.kind !== "event.recorded" || c.description.includes(o.payload.message)));
}
function drawChanges() {
  const list = app.model.r.changes || [];
  if (!list.length) return null;
  const onset = app.model.onset, body = h("tbody", {});
  const fill = (n) => body.replaceChildren(...list.slice(0, n).map((c) => {
    const facts = factFor(c).map((o) => o.id), at = Date.parse(c.timestamp);
    return h("tr", { class: facts.length ? "pick" : null, "data-facts": facts.length ? facts.join(" ") : null, onclick: facts.length ? () => chooseFacts(facts) : null },
      h("td", { class: "when", title: clock.format(new Date(at)) }, onset === null ? day.format(new Date(at)) : offset(at - onset)), h("td", { class: "say" }, c.description), h("td", { class: "who" }, `${c.resource.kind} ${c.resource.name}`),
      h("td", {}, h("div", { class: "gauge", title: `Relevance ${pct(c.relevance)}` }, h("i", { css: { width: pct(c.relevance) } }))), h("td", { class: "num" }, pct(c.relevance)));
  }));
  fill(6);
  const btn = list.length > 6 && h("button", { class: "act", type: "button", onclick: (e) => { fill(list.length); paint(); e.currentTarget.remove(); } }, `Show all ${list.length}`);
  return part("What changed", "Ranked by time, ownership and distance to the workload", h("div", { class: "scroll" }, h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, "When"), h("th", {}, "Change"), h("th", {}, "Resource"), h("th", {}, "Relevance"), h("th", {}))), body)), btn);
}
function drawFacts() {
  const { obs, events, byFact, onset } = app.model, at = new Map(events.map((e) => [e.o.id, e]));
  const all = [...obs.values()].sort((a, b) => Date.parse(a.timestamp) - Date.parse(b.timestamp)), body = h("tbody", {});
  let q = "", cited = false;
  const fill = () => {
    const rows = all.filter((o) => (!cited || byFact.has(o.id)) && (!q || JSON.stringify(o).toLowerCase().includes(q)));
    body.replaceChildren(...(rows.length ? rows.slice(0, 300).map((o) => {
      const e = at.get(o.id), t = Date.parse(o.timestamp);
      return h("tr", { class: "pick", "data-facts": o.id, tabindex: 0, onclick: () => chooseFacts([o.id]), onkeydown: (ev) => { if (ev.key === "Enter") chooseFacts([o.id]); } },
        h("td", { class: "when", title: e ? clock.format(new Date(t)) : null }, e && onset !== null ? offset(t - onset) : "no time"), h("td", { class: "say" }, h("i", { class: "dot", "data-role": roleOf(o) || null }), say(o)), h("td", { class: "who" }, `${o.resource.kind} ${o.resource.name}`), h("td", { class: "who" }, o.source.system), h("td", {}, citeTags([o.id])));
    }) : [h("tr", {}, h("td", { colspan: 5 }, "No fact matches."))]));
    paint();
  };
  fill();
  const only = h("button", { class: "act", type: "button", "aria-pressed": "false", onclick: (e) => { cited = !cited; e.currentTarget.setAttribute("aria-pressed", String(cited)); e.currentTarget.textContent = cited ? "Show all facts" : "Only cited facts"; fill(); } }, "Only cited facts");
  return part("Every fact in the record", `${byFact.size} of ${all.length} used in a score`, [h("p", { css: { "margin-bottom": "10px" } }, h("input", { class: "field", type: "search", placeholder: "Search messages, names and values", "aria-label": "Search facts", oninput: (e) => { q = e.target.value.trim().toLowerCase(); fill(); } })),
    h("div", { class: "scroll" }, h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, "When"), h("th", {}, "Fact"), h("th", {}, "Resource"), h("th", {}, "Source"), h("th", {}, "Evidence"))), body))], only);
}

// ---------------------------------------------------------------- lens

function show(v) {
  if (Array.isArray(v)) return v.every((x) => typeof x !== "object") ? v.join("\n") : JSON.stringify(v, null, 1);
  return v !== null && typeof v === "object" ? JSON.stringify(v, null, 1).replace(/^\{\n|\n\}$|"/g, "").replace(/^ /gm, "") || "none" : String(v);
}
// changeLines writes a diff as "memory limit of app: 1Gi to 256Mi", one per line.
const changeLines = (list) => list.map((c) => {
  const from = c.from ?? c.image_from, to = c.to ?? c.image_to, of = c.container ? ` of ${c.container}` : c.path ? ` (${c.path})` : c.configmap ? ` ${c.key} of ${c.configmap}` : "";
  return `${c.field}${c.env ? ` ${c.env}` : ""}${of}${from !== undefined || to !== undefined ? `: ${from} to ${to}` : ""}`;
}).join("\n") || "nothing in this workload";
function factCard(o) {
  const pairs = Object.entries(o.payload || {}).filter(([k, v]) => v !== "" && v !== null && k !== "diff_read").map(([k, v]) => [k, k === "changes" && Array.isArray(v) ? changeLines(v) : v]);
  return h("article", { class: "fact" },
    h("header", {}, h("h3", {}, h("i", { class: "dot", "data-role": roleOf(o) || null }), say(o)), h("p", {}, `${o.resource.kind} ${o.resource.name}, ${zero(o.timestamp) ? "no time" : clock.format(new Date(o.timestamp))}`)),
    h("dl", { class: "pairs" }, pairs.map(([k, v]) => [h("dt", {}, k.replaceAll("_", " ")), h("dd", {}, show(v))])),
    h("p", { class: "origin" }, `Read from ${o.source.system}: `, h("code", {}, o.source.query || "no query recorded"), h("br"), `Fact ${o.id}`));
}
function drawLens() {
  const { model, pick } = app, lens = $("lens");
  if (!model || !pick) { lens.replaceChildren(); return; }
  const line = pick.cite && model.lines.find((l) => l.cite === pick.cite);
  const ids = [...pickedFacts()], i = line ? model.lines.indexOf(line) : -1;
  const step = (d) => stepEvidence(d);
  const close = h("button", { class: "act lens-close", type: "button", onclick: () => { lens.hidden = true; } }, "Close");
  const cards = ids.map((f) => model.obs.get(f)).filter(Boolean), first = cards.slice(0, 5), box = h("div", {}, first.map(factCard));
  const head = line
    ? [h("div", { class: "lens-step" }, h("span", { class: "cite", "data-on": true }, line.cite), h("span", { class: "grow" }, `${line.delta < 0 ? "−" : "+"}${Math.abs(Math.round(line.delta))} points`), h("button", { class: "act", type: "button", disabled: i <= 0, onclick: () => step(-1) }, "Previous"), h("button", { class: "act", type: "button", disabled: i >= model.lines.length - 1, onclick: () => step(1) }, "Next"), close),
      h("h2", {}, line.label.replace(/^contradicting: /, "Against: ")),
      h("p", { class: "sum" }, `${line.delta < 0 ? "Speaks against" : "Supports"} explanation ${line.cause + 1}, "${model.causes[line.cause].claim.split(":")[0]}". `, cards.length ? `Read from ${count(cards.length, "fact")}:` : "No raw fact is linked to this line.")]
    : [h("div", { class: "lens-step" }, h("span", { class: "grow" }, count(cards.length, "fact")), close),
      citeTags(ids) ? h("p", { class: "sum", css: { "margin-top": "8px" } }, "Used as evidence in ", citeTags(ids)) : h("p", { class: "sum", css: { "margin-top": "8px" } }, "Not used in any score.")];
  lens.replaceChildren(h("div", { class: "lens-in" }, head, box,
    cards.length > 5 && h("button", { class: "act more", type: "button", onclick: (e) => { box.replaceChildren(...cards.map(factCard)); e.currentTarget.remove(); } }, `Show ${cards.length - 5} more`)));
  lens.scrollTop = 0;
}
function stepEvidence(d) {
  const { lines } = app.model || {};
  if (!lines?.length) return;
  const i = lines.findIndex((l) => l.cite === app.pick?.cite);
  const next = lines[Math.min(Math.max(i + d, 0), lines.length - 1)];
  choose({ cite: next.cite }, { scroll: true });
}

// ---------------------------------------------------------------- actions

async function investigate(target, btn) {
  if (btn) btn.disabled = true;
  toast(`Investigating ${target}`);
  try {
    const res = await ask("/v1/investigate", { target });
    const id = (res.meta?.record_id || "").split(/[\\/]/).pop().replace(/\.jsonl$/, "");
    await loadRows();
    if (id) go(`/incidents/${encodeURIComponent(id)}`); else toast("Done, but the record could not be saved");
  } catch (e) { toast(e.message); } finally { if (btn) btn.disabled = false; }
}

// Risks have a table of their own, so that nobody counts them as broken.
const riskPart = (risks) => risks.length ? [part(count(risks.length, "risk"), "Not broken, but they can stop something", h("div", { class: "scroll" }, h("table", {},
  h("thead", {}, h("tr", {}, h("th", {}, "Urgency"), h("th", {}, "Object"), h("th", {}, "Risk"), h("th", {}, "Who acts"), h("th", {}, "Next"))),
  h("tbody", {}, risks.map((k) => h("tr", {}, h("td", {}, k.urgency), h("td", { class: "what" }, h("strong", {}, k.target.name), h("br"), h("span", { class: "row-age" }, k.target.namespace ? `${k.target.kind} in ${k.target.namespace}` : k.target.kind)),
    h("td", { class: "say" }, `${k.text}. ${k.detail || ""}${k.blocks ? ` It already stops ${k.blocks} of the workloads above.` : ""}`), h("td", { title: k.who?.reason }, k.who ? whoText(k.who) : ""), h("td", { class: "say" }, k.next)))))))] : [];

function drawScan() {
  const out = h("div", {});
  if (!app.server.live) {
    $("case").replaceChildren(note("Scan needs a cluster", h("p", {}, "This server only shows sample incidents. Start it with access to a cluster to rank everything that is broken right now:"), command("kubetective serve --listen 127.0.0.1:8080")));
    return;
  }
  const ns = h("input", { class: "field", placeholder: "All namespaces", "aria-label": "Namespace" });
  const btn = h("button", { class: "act lead", type: "button" }, "Scan the cluster");
  const run = async () => {
    btn.disabled = true; btn.textContent = "Scanning";
    try {
      const r = await ask("/v1/scan", { namespace: ns.value.trim() }), items = r.items || [], early = r.too_early || [];
      const again = (r.restarted || []).filter((x) => x.severity === "WARNING").length;
      const more = (list) => list.length > 5 ? `${list.slice(0, 5).join(", ")} and ${list.length - 5} more` : list.join(", ");
      const own = items.every((x) => !x.type || x.type === "workload");
      const context = (x) => [x.hook_of && `It is the ${x.hook_of}, so that update failed.`, x.since && `Since ${day.format(new Date(x.since))}.`, x.objects?.count > 1 && `Such as ${x.objects.examples.join(", ")}.`,
        x.affects?.length && `Holds back ${more(x.affects)}.`, x.also_failing?.length && `Also failing because of it: ${more(x.also_failing)}.`].filter(Boolean).join(" ");
      const custom = r.custom_resources || {};
      const gaps = [...(r.notes || []).map((s) => `${s[0].toUpperCase()}${s.slice(1)}.`),
        custom.not_allowed?.length && `This server may not read ${count(custom.not_allowed.length, "kind")} of custom resources: ${more(custom.not_allowed)}.`,
        custom.limits?.length && `Not all custom resources were read: ${custom.limits.join(", ")}.`, r.notice && `${r.notice[0].toUpperCase()}${r.notice.slice(1)}.`,
        r.unchecked?.length && `Not checked, because this server could not read them: ${r.unchecked.join(", ")}.`,
        r.not_covered?.length && `A scan never checks: ${r.not_covered.join(", ")}.`].filter(Boolean).map((s) => h("p", {}, s));
      const letter = (i) => String.fromCharCode(65 + i), groups = r.groups || [], inGroup = (x) => groups.findIndex((g) => g.id === x.group);
      const common = groups.length ? part("What the broken workloads have in common", "", groups.map((g, i) => h("div", {}, h("p", {}, h("strong", {}, `${letter(i)}. ${g.text}.`)),
        h("p", { class: "row-age" }, [g.basis === "comparison" && "A common trait, not a proven cause.", ...(g.facts || []).map((f) => `${f[0].toUpperCase()}${f.slice(1)}.`),
          g.also?.length && `The same pods share ${g.also.join(" and ")}, so the numbers do not tell these apart.`, `Workloads: ${more(g.workloads)}.`].filter(Boolean).join(" ")),
        h("p", {}, `Who acts: ${whoText(g.who)}. Next: ${g.next}`)))) : null;
      out.replaceChildren(...[common, items.length ? part(count(items.length, own ? "broken workload" : "problem"), `${r.pods_scanned} pods checked${r.skipped ? `, ${r.skipped} more not analyzed` : ""}`, h("div", { class: "scroll" }, h("table", {},
        h("thead", {}, h("tr", {}, h("th", {}), h("th", {}, own ? "Workload" : "What"), h("th", {}, "Cause"), h("th", {}, "Who acts"), h("th", {}, "Next"), h("th", { class: "num" }, "Pods failing"), h("th", { class: "num" }, "Called by"), h("th", { class: "num" }, "Score"), h("th", {}))),
        h("tbody", {}, items.map((x) => h("tr", {}, h("td", {}, sevIcon(x.severity)), h("td", { class: "what" }, h("strong", {}, x.target.name), h("br"), h("span", { class: "row-age" }, x.target.namespace ? `${x.target.kind} in ${x.target.namespace}` : x.target.kind)), h("td", { class: "say" }, x.error || x.cause || x.symptom, inGroup(x) >= 0 ? h("div", { class: "row-age" }, `Belongs to ${letter(inGroup(x))}.`) : null, context(x) ? h("div", { class: "row-age" }, context(x)) : null), h("td", { title: x.who?.reason }, x.who ? whoText(x.who) : ""), h("td", { class: "say" }, x.next || ""),
          h("td", { class: "num" }, x.pods_total ? `${x.pods_failing} of ${x.pods_total}` : "None"), h("td", { class: "num" }, x.dependents || 0), h("td", { class: "num" }, x.confidence ? pct(x.confidence) : "None"), h("td", {}, x.type === "custom-resource" ? null : h("button", { class: "act", type: "button", onclick: (e) => investigate(refText(x.target), e.currentTarget) }, "Investigate"))))))))
        : early.length ? note("Too early to say whether something is broken", h("p", {}, `${count(early.length, "thing")} changed a moment ago. ${r.pods_scanned} pods checked.`))
          : again ? note("Nothing fails right now", h("p", {}, `${count(again, "workload")} crashed more than once and can fail again. ${r.pods_scanned} pods checked.`))
          : note("Nothing is broken", h("p", {}, `${r.pods_scanned} pods checked.`)),
        ...(early.length ? [part("Too early to say", "Scan again in some minutes", h("div", {}, ...early.map((x) => h("p", {}, h("strong", {}, refText(x.target)), `: ${x.cause}`))))] : []),
        ...(r.restarted?.length ? [part("Restarted", "Not broken now", h("div", {}, ...r.restarted.map((x) => h("p", {}, x.severity === "WARNING" ? sevIcon(x.severity) : null, h("strong", {}, refText(x.target)), `: ${x.cause}${x.next ? `. Next: ${x.next}` : ""}`))))] : []), ...riskPart(r.risks || []), ...gaps].filter(Boolean));
    } catch (e) { out.replaceChildren(note("The scan did not finish", h("p", {}, e.message))); }
    btn.disabled = false; btn.textContent = "Scan the cluster";
  };
  btn.addEventListener("click", run);
  ns.addEventListener("keydown", (e) => { if (e.key === "Enter") run(); });
  $("case").replaceChildren(h("header", { class: "case-head" }, h("h1", { class: "verdict" }, "What is broken right now"), h("p", { class: "because" }, "Reads the cluster once and ranks every broken workload, failed update and unready custom resource by severity and by how many others it holds back. Nothing is changed."), h("div", { class: "scan-form" }, ns, btn)), out);
}

// ---- before an upgrade

const drainText = { blocks: "Blocks", hurts: "Hurts", note: "Note" };
function drawUpgrade() {
  const out = h("div", {});
  if (!app.server.live) {
    $("case").replaceChildren(note("This check needs a cluster", h("p", {}, "This server only shows sample incidents. Start it with access to a cluster:"), command("kubetective serve --listen 127.0.0.1:8080")));
    return;
  }
  const sel = h("input", { class: "field", placeholder: "All nodes, or labels such as pool=general", "aria-label": "Labels of the nodes" });
  const btn = h("button", { class: "act lead", type: "button" }, "Check the nodes");
  const run = async () => {
    btn.disabled = true; btn.textContent = "Checking";
    try {
      const r = await ask("/v1/upgrade-check", { selector: sel.value.trim() }), list = r.findings || [];
      const more = (l) => l.length > 5 ? `${l.slice(0, 5).join(", ")} and ${l.length - 5} more` : l.join(", ");
      const rest = [...(r.unchecked || []).map((g) => `Not checked: ${g.resource} (${g.reason}). Missing: ${g.missing}.`), `Never checked: ${r.not_covered.join(", ")}.`].map((s) => h("p", {}, s));
      const sum = `${count(r.nodes.length, "node")}, and ${count(r.pods_moved, "pod")} that a drain moves${r.to_version ? `, for an upgrade to ${r.to_version}` : ""}`;
      out.replaceChildren(list.length ? part(`${r.counts.blocks} block, ${r.counts.hurts} hurt`, sum, h("div", { class: "scroll" }, h("table", {},
        h("thead", {}, h("tr", {}, h("th", {}, "Level"), h("th", {}, "Object"), h("th", {}, "What happens"), h("th", {}, "Who acts"), h("th", {}, "Next"))),
        h("tbody", {}, list.map((f) => h("tr", {}, h("td", {}, drainText[f.level] || f.level), h("td", { class: "what" }, h("strong", {}, f.target.name), h("br"), h("span", { class: "row-age" }, f.target.namespace ? `${f.target.kind} in ${f.target.namespace}` : f.target.kind)),
          h("td", { class: "say" }, `${f.text}.`, f.nodes?.length && f.target.kind !== "node" ? h("div", { class: "row-age" }, `On ${more(f.nodes)}`) : null), h("td", { title: f.who?.reason }, f.who ? whoText(f.who) : ""), h("td", { class: "say" }, f.next)))))))
        : note("Nothing was found that stops a drain or hurts", h("p", {}, `${sum}.`)), ...rest);
    } catch (e) { out.replaceChildren(note("The check did not finish", h("p", {}, e.message))); }
    btn.disabled = false; btn.textContent = "Check the nodes";
  };
  btn.addEventListener("click", run);
  sel.addEventListener("keydown", (e) => { if (e.key === "Enter") run(); });
  $("case").replaceChildren(h("header", { class: "case-head" }, h("h1", { class: "verdict" }, "Before an upgrade"), h("p", { class: "because" }, "Says what will block or hurt when the nodes are drained one after the other. Nothing is drained or changed."), h("div", { class: "scan-form" }, sel, btn)), out);
}

// ---- changes

function drawChangeList() {
  if (!app.server.live) {
    $("case").replaceChildren(note("Changes need a cluster", h("p", {}, "This server only shows sample incidents. Start it with access to a cluster to list what changed:"), command("kubetective serve --listen 127.0.0.1:8080")));
    return;
  }
  const out = h("div", {});
  const ns = h("input", { class: "field", placeholder: "All namespaces", "aria-label": "Namespace" });
  const since = h("input", { class: "field", placeholder: "Back, e.g. 3h", "aria-label": "How far back" });
  const around = h("input", { class: "field", placeholder: "Around 14:05", "aria-label": "Around a time in UTC" });
  const btn = h("button", { class: "act lead", type: "button" }, "List changes");
  const upper = (s) => `${s[0].toUpperCase()}${s.slice(1)}`;
  const run = async (page) => {
    btn.disabled = true; btn.textContent = "Reading";
    try {
      const r = await ask("/v1/changes", page ? { page } : { namespace: ns.value.trim(), since: since.value.trim(), around: around.value.trim() });
      const gaps = [r.notice && `${upper(r.notice)}.`, r.unchecked?.length && `Not checked, because this server could not read them: ${r.unchecked.join(", ")}.`, r.limits?.length && `Not complete: ${r.limits.join(", ")}.`]
        .filter(Boolean).map((s) => h("p", {}, s));
      const next = r.next ? h("button", { class: "act", type: "button", onclick: () => run(r.next) }, "Next page") : null;
      const table = h("div", { class: "scroll" }, h("table", {}, h("thead", {}, h("tr", {}, h("th", {}, "Time"), h("th", {}, "Object"), h("th", {}, "Change"), h("th", {}, "By"))),
        h("tbody", {}, r.changes.map((c) => { const [kind, ...name] = c.object.split("/");
          return h("tr", {}, h("td", {}, day.format(new Date(c.at))), h("td", { class: "what" }, h("strong", {}, name.at(-1)), h("br"), h("span", { class: "row-age" }, name.length > 1 ? `${kind} in ${name[0]}` : kind)),
            h("td", { class: "say" }, upper(c.text), c.hint ? h("div", { class: "row-age" }, "A hint, not certain.") : null), h("td", {}, c.by || "")); }))));
      const undated = r.undated?.length ? part("Time not known", "They may belong here, or be older", h("ul", {}, r.undated.map((u) => { const limits = [u.after && `after ${day.format(new Date(u.after))}`, u.before && `not after ${day.format(new Date(u.before))}`].filter(Boolean);
        return h("li", {}, h("strong", {}, u.object), ` ${u.text}.`, limits.length ? h("div", { class: "row-age" }, `It was ${limits.join(" and ")}.`) : null); }))) : null;
      out.replaceChildren(...[r.total ? part(count(r.total, "change"), `${r.offset + 1} to ${r.offset + r.changes.length}, ${r.order === "newest-first" ? "newest first" : "oldest first"}`, table) : note("No change was found", h("p", {}, "That does not mean that nothing changed. The list below says what it cannot show.")),
        next, undated, ...gaps, h("p", {}, "What this list cannot show:"), h("ul", {}, r.not_visible.map((s) => h("li", {}, `${upper(s)}.`)))].filter(Boolean));
    } catch (e) { out.replaceChildren(note("The list did not finish", h("p", {}, e.message))); }
    btn.disabled = false; btn.textContent = "List changes";
  };
  btn.addEventListener("click", () => run());
  for (const f of [ns, since, around]) f.addEventListener("keydown", (e) => { if (e.key === "Enter") run(); });
  $("case").replaceChildren(h("header", { class: "case-head" }, h("h1", { class: "verdict" }, "What changed"), h("p", { class: "because" }, "New versions, syncs, scaling, nodes and rules of the cluster in a time window. This is a list and no verdict: a change before a failure is not always its cause. Nothing is changed."), h("div", { class: "scan-form" }, ns, since, around, btn)), out);
}

// ---- finder

function openFinder() {
  const box = $("finder"), list = h("ul", { class: "finds", role: "listbox", id: "finds" });
  let items = [], at = 0;
  const input = h("input", { type: "text", placeholder: app.server.live ? "Name, cause, or a target like deployment/prod/checkout" : "Name or cause", "aria-label": "Find", role: "combobox", "aria-expanded": "true", "aria-controls": "finds", autocomplete: "off" });
  const mark = () => { [...list.children].forEach((n, i) => n.setAttribute("aria-selected", String(i === at))); list.children[at]?.scrollIntoView({ block: "nearest" }); };
  const run = () => { const it = items[at]; if (it) { box.close(); it.run(); } };
  const fill = () => {
    const q = input.value.trim(), low = q.toLowerCase();
    items = [];
    if (app.server.live && /^[a-z]+\/[^/\s]+(\/[^/\s]+)?$/i.test(q)) items.push({ text: `Investigate ${q} now`, hint: "live cluster", run: () => investigate(q) });
    for (const r of app.rows) if (!low || [r.target, r.cause, statusText(r.status)].join(" ").toLowerCase().includes(low)) items.push({ text: `${splitTarget(r.target).name}: ${r.cause || statusText(r.status)}`, hint: statusText(r.status), run: () => go(`/incidents/${encodeURIComponent(r.id)}`) });
    for (const c of [{ text: "Scan the cluster", hint: "view", run: () => go("/scan") }, { text: "Check before an upgrade", hint: "view", run: () => go("/upgrade") }, { text: "List what changed", hint: "view", run: () => go("/changes") }, { text: "Keyboard shortcuts", hint: "?", run: openKeys }]) if (!low || c.text.toLowerCase().includes(low)) items.push(c);
    items = items.slice(0, 40); at = 0;
    list.replaceChildren(...(items.length ? items.map((it, i) => h("li", { role: "option", onclick: () => { at = i; run(); }, onmousemove: () => { if (at !== i) { at = i; mark(); } } }, h("span", { class: "say" }, it.text), h("span", { class: "hint" }, it.hint))) : [h("li", {}, h("span", { class: "hint" }, "Nothing matches."))]));
    mark();
  };
  input.addEventListener("input", fill);
  input.addEventListener("keydown", (e) => {
    if (e.key === "ArrowDown") { at = Math.min(at + 1, items.length - 1); mark(); e.preventDefault(); }
    if (e.key === "ArrowUp") { at = Math.max(at - 1, 0); mark(); e.preventDefault(); }
    if (e.key === "Enter") { e.preventDefault(); run(); }
  });
  box.replaceChildren(input, list);
  fill(); box.showModal(); input.focus();
}
function openKeys() {
  const rows = [["Ctrl K", "Find an incident, or investigate a target"], ["J  K", "Next and previous incident"], ["N  P", "Next and previous piece of evidence"], ["/", "Filter the incident list"], ["Esc", "Close"], ["?", "Show this list"]];
  $("keys").replaceChildren(h("h2", {}, "Keyboard shortcuts"), h("dl", {}, rows.map(([k, t]) => [h("dt", {}, k.split("  ").map((x) => [h("kbd", {}, x), " "])), h("dd", {}, t)])));
  $("keys").showModal();
}

// ---------------------------------------------------------------- routes

function go(path) { history.pushState(null, "", path); route(); }

async function route() {
  const m = /^\/incidents\/([^/]+)$/.exec(location.pathname), scan = location.pathname === "/scan", upgrade = location.pathname === "/upgrade", changes = location.pathname === "/changes";
  app.view = scan ? "scan" : upgrade ? "upgrade" : changes ? "changes" : "incidents";
  document.querySelectorAll("[data-view]").forEach((a) => (a.dataset.view === app.view ? a.setAttribute("aria-current", "page") : a.removeAttribute("aria-current")));
  $("desk").classList.toggle("wide", scan || upgrade || changes);
  $("desk").classList.toggle("reading", Boolean(m));
  if (scan) { app.id = ""; app.model = app.pick = null; document.title = "Live scan, KubeTective"; drawScan(); return; }
  if (upgrade) { app.id = ""; app.model = app.pick = null; document.title = "Before an upgrade, KubeTective"; drawUpgrade(); return; }
  if (changes) { app.id = ""; app.model = app.pick = null; document.title = "Changes, KubeTective"; drawChangeList(); return; }
  let id = m ? decodeURIComponent(m[1]) : "";
  if (!id && app.rows.length) id = app.rows.find((r) => !r.error)?.id || ""; // the list alone would leave two thirds of the desk empty
  app.id = id;
  drawQueue();
  if (!id) {
    app.model = app.pick = null; drawLens();
    $("case").replaceChildren(note("No incidents recorded yet", h("p", {}, "Every investigation is recorded and shows up here. Start with one workload, or let a scan find the broken ones:"), command("kubetective investigate deployment/checkout -n prod"), command("kubetective scan")));
    return;
  }
  try {
    const report = await ask(`/v1/incidents/${encodeURIComponent(id)}/report`);
    if (app.id !== id) return; // the person moved on
    app.report = report; app.model = digest(report); app.pick = null;
    const want = decodeURIComponent(location.hash.slice(1)), line = app.model.lines.find((l) => l.cite === want) || app.model.lines[0];
    document.title = `${splitTarget(refText(report.result.incident.target)).name}: ${statusText(report.result.incident.status)}, KubeTective`;
    drawCase();
    if (line) choose({ cite: line.cite }, { keepUrl: true });
    else { const f = [...app.model.obs.values()].filter((o) => roleOf(o) === "broke").map((o) => o.id); if (f.length) choose({ facts: f }, { keepUrl: true }); else drawLens(); }
    if (matchMedia("(max-width: 1240px)").matches) $("lens").hidden = true;
    $("case").scrollTop = 0;
  } catch (e) {
    if (app.id !== id) return;
    app.model = app.pick = null; drawLens();
    $("case").replaceChildren(note("This incident cannot be shown", h("p", {}, e.message), h("p", {}, h("a", { href: "/", "data-nav": true }, "Back to all incidents"))));
  }
}
async function loadRows() {
  const d = await ask("/v1/incidents?view=summary");
  app.rows = d.items || []; app.total = d.total || 0;
}

document.addEventListener("click", (e) => {
  const a = e.target.closest("a[data-nav]");
  if (!a || e.ctrlKey || e.metaKey || e.shiftKey || e.button) return;
  e.preventDefault(); go(a.getAttribute("href"));
});
document.addEventListener("keydown", (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") { e.preventDefault(); if (!$("finder").open) openFinder(); return; }
  if (e.ctrlKey || e.metaKey || e.altKey || e.target.matches("input, textarea") || document.querySelector("dialog[open]")) return;
  const move = (d) => { const rows = visibleRows(), i = rows.findIndex((r) => r.id === app.id), n = rows[Math.min(Math.max(i + d, 0), rows.length - 1)]; if (n && n.id !== app.id) go(`/incidents/${encodeURIComponent(n.id)}`); };
  if (e.key === "j") move(1);
  else if (e.key === "k") move(-1);
  else if (e.key === "n") stepEvidence(1);
  else if (e.key === "p") stepEvidence(-1);
  else if (e.key === "/") { e.preventDefault(); $("queue-find")?.focus(); }
  else if (e.key === "?") openKeys();
});
for (const id of ["finder", "keys"]) $(id).addEventListener("click", (e) => { if (e.target === e.currentTarget) e.currentTarget.close(); });
$("open-finder").addEventListener("click", openFinder);
addEventListener("popstate", route);
let wide = 0;
new ResizeObserver(([e]) => { const w = Math.round(e.contentRect.width); if (w !== wide && app.model) { wide = w; app.redraw.forEach((f) => f()); } }).observe($("case"));

(async () => {
  $("queue").replaceChildren(h("p", { class: "wait" }, "Reading the records"));
  try {
    app.server = await ask("/v1/server");
    $("server").textContent = `${app.server.demo ? "Sample data" : app.server.live ? "Live cluster" : "Records only"}, ${app.server.version}`;
    await loadRows();
  } catch (e) {
    $("queue").replaceChildren(h("p", { class: "wait" }, e.message));
    return;
  }
  route();
})();
