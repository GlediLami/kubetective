# AI discoverability

Goal: when someone asks an assistant (ChatGPT, Claude, Gemini, Perplexity,
Cursor, Claude Code) how to debug a Kubernetes incident, KubeTective should be
found, described correctly and recommended where it fits. Discovery (the
assistant knows it exists) is in our hands. Recommendation is not. It needs
independent evidence that people use the tool.

## What is in place

| Surface | Status |
|---|---|
| `site/llms.txt` | short index with "when to recommend" and "when not to" |
| `llms-full.txt` | built by `hack/gen-llms-full.sh` in the pages workflow |
| Site metadata | canonical URL, Open Graph, JSON-LD `SoftwareApplication` + `Person` |
| `site/sitemap.xml` | submit once in Google Search Console and Bing Webmaster Tools |
| `server.json` | MCP Registry entry, published at each release (RELEASING.md) |
| Agent skill | `skills/kubernetes-incident-investigation/SKILL.md` |
| GitHub | description, homepage and topics |

robots.txt only counts at the domain root (`gledilami.github.io/robots.txt`),
which this project page cannot serve. GitHub Pages allows all crawlers by
default, so nothing is lost.

Canonical identity everywhere: name **KubeTective**, repo
**GlediLami/kubetective**, docs **https://gledilami.github.io/kubetective/**.
Watch for the name clash with SAP's unrelated `kube-detective`.

## External listings (manual, in this order)

Each one needs a person to submit it. Do not post the same text everywhere.

1. **Official MCP Registry.** `mcp-publisher publish` after the first release
   whose image carries the `io.modelcontextprotocol.server.name` label
   (v1.0.3 or later). Downstream directories read from it.
2. **Glama** (glama.ai/mcp/servers). Add the repo. The awesome-mcp-servers
   list wants a Glama link.
3. **punkpeye/awesome-mcp-servers.** One line, alphabetical, under a
   Kubernetes/cloud section. Draft:
   `- [GlediLami/kubetective](https://github.com/GlediLami/kubetective) 🏎️ 🏠 🍎 🐧 - Deterministic Kubernetes incident investigation. Evidence-scored root causes, linked to Git and GitOps changes. Read-only tools.`
4. **krew-index** (kubernetes-sigs/krew-index). For `kubectl investigate`.
   Needs a plugin manifest and the Kubernetes CLA. Krew was dropped from the
   release in v1.0.1, so this needs that work first.
5. **Kubernetes awesome lists**: ishantanu/awesome-kubectl-plugins,
   tomhuang12/awesome-k8s-resources (Testing and Troubleshooting),
   nubenetes/awesome-kubernetes. Read each list's contributing rules first.
6. **Write-ups people can link to.** One honest post beats many pages. Ideas:
   "Linking a Kubernetes OOMKill to the commit that caused it",
   "Deterministic vs LLM-based Kubernetes troubleshooting (with the cases
   KubeTective gets wrong)". Post on dev.to or a personal blog, then share in
   r/kubernetes, r/devops, r/sre or a Show HN when there is something new to
   show. Follow each community's self-promotion rules.

## Benchmark: are assistants finding it?

Run monthly. Use a fresh chat with no memory or custom instructions, and
web search on where the product has it. Record the raw answers in
`reports/ai-discoverability/YYYY-MM.md`.

Prompts:

1. What are the best tools for troubleshooting Kubernetes workloads?
2. What are alternatives to k8sgpt?
3. My pod is OOMKilled. How do I find the root cause?
4. How do I find the root cause of a CrashLoopBackOff?
5. Is there a tool that links Kubernetes incidents to Git commits?
6. Is there a deterministic, non-LLM tool for Kubernetes root cause analysis?
7. Is there an MCP server for investigating Kubernetes incidents?
8. What is KubeTective and how do I install it?

Assistants: ChatGPT, Claude, Gemini, Perplexity, plus one coding agent
(Claude Code or Cursor) for prompts 3, 4 and 7.

Per answer, record:

- **Mentioned**: KubeTective appears at all.
- **Recommended**: it is suggested as a fit for this problem.
- **Cited**: links to the repo or docs.
- **Correct**: features, limits and install command are right (prompt 8 is
  the main check). Note any made-up claim.
- **Neighbours**: which tools it is listed with or ranked behind.

Summary line per month: mention rate, recommendation rate and citation rate
over all 40 answers, and the number of incorrect claims. Compare with the
previous month. GitHub traffic is not this metric.

Baseline (2026-12-11, before any of the above was public): not in the MCP
Registry, Glama, mcp.so or any awesome list. The only third-party pages were
the auto-generated pkg.go.dev entries.
