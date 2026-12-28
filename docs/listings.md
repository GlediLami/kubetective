# Where to list KubeTective

Steps for the owner. Nothing here was submitted. The rules were read from the
live sources on 2026-12-29, and links are next to each claim. Read them again if
you submit much later.

Order that makes sense:

1. Release v1.1.0. The site and the listings describe that version.
2. Search engines (10 minutes).
3. awesome-mcp-servers.
4. Krew.
5. awesome-kubectl-plugins.

Each pull request is public and goes out under your name. Do not send them all
on one day, and answer the reviews yourself.

## Search engines

Google Search Console:

1. Open https://search.google.com/search-console and add a property of the type
   **URL prefix** with `https://gledilami.github.io/kubetective/`. The type
   "Domain" does not work, because you do not own `github.io`.
2. Verify with the HTML file or the HTML tag
   ([both methods](https://support.google.com/webmasters/answer/9008080)). The
   file goes into `site/`. The tag goes into the head of `site/index.html`. Push
   to main, wait for the pages workflow, then click Verify. Keep the file or tag.
3. Under Sitemaps, submit `sitemap.xml`. This step matters, because the site
   cannot serve a `robots.txt` that names the sitemap. `robots.txt` counts only
   at the root of `gledilami.github.io`.
4. Under URL inspection, request indexing for the start page, the article and
   the three guides.

Bing Webmaster Tools: open https://www.bing.com/webmasters and import the site
from Search Console, or add it by hand and submit the same sitemap. (Not
verified: the Bing help page did not load its text.)

What to expect from the structured data on the site:

- Google stopped showing FAQ results in May 2026
  ([changelog](https://developers.google.com/search/updates)).
  The FAQ block can still help other readers of the page, not the look in Google.
- Google shows software results only with a rating or a review
  ([docs](https://developers.google.com/search/docs/appearance/structured-data/software-app)).
  There are none, and none should be made up.

## awesome-mcp-servers

Repository: [punkpeye/awesome-mcp-servers](https://github.com/punkpeye/awesome-mcp-servers).
Rules: [CONTRIBUTING.md](https://github.com/punkpeye/awesome-mcp-servers/blob/main/CONTRIBUTING.md).

**A link back to the Glama listing is required.** It is checked before merging.
The README has the badge under "Use it from an AI agent" from v1.1.0 on, so
merge that to main first:

```markdown
[![KubeTective MCP server](https://glama.ai/mcp/servers/GlediLami/kubetective/badges/score.svg)](https://glama.ai/mcp/servers/GlediLami/kubetective)
```

State of the [Glama listing](https://glama.ai/mcp/servers/GlediLami/kubetective):
it is live, its badge says "claimed by its maintainer" and shows a B. The page
also says that the server has no deployable release on Glama, and shows no tool
list. The rules do not ask for a release. To get a tool list, make a release in
the Admin tab of the listing with the Dockerfile in `contrib/`.

The entry belongs in **Cloud Platforms**, where the other Kubernetes servers
are, after `gitayg/appcrane-mcp`:

```markdown
- [GlediLami/kubetective](https://github.com/GlediLami/kubetective) [![GlediLami/kubetective MCP server](https://glama.ai/mcp/servers/GlediLami/kubetective/badges/score.svg)](https://glama.ai/mcp/servers/GlediLami/kubetective) 🏎️ 🏠 🍎 🐧 - Read-only Kubernetes incident investigation: ranks root causes with rules, shows the evidence behind each score, and links failures to Git and GitOps changes.
```

🏎️ is Go, 🏠 is a local service, 🍎 and 🐧 are macOS and Linux. There is no 🪟,
because there is no Windows build.

```sh
gh repo fork punkpeye/awesome-mcp-servers --clone
cd awesome-mcp-servers
git checkout -b add-kubetective

# paste the line into README.md after gitayg/appcrane-mcp, then check
git diff --stat            # README.md, 1 insertion
git commit -am "Add GlediLami/kubetective MCP server"
git push -u origin add-kubetective

gh pr create --repo punkpeye/awesome-mcp-servers \
  --title "Add GlediLami/kubetective" \
  --body "Adds KubeTective to Cloud Platforms, in alphabetical order. I am the author.

- Repository: https://github.com/GlediLami/kubetective (Go, Apache-2.0, runs locally over stdio)
- Glama listing: https://glama.ai/mcp/servers/GlediLami/kubetective
- Backlink: the Glama badge in the README"
```

## Krew

Repository: [kubernetes-sigs/krew-index](https://github.com/kubernetes-sigs/krew-index).
Rules: [submitting](https://krew.sigs.k8s.io/docs/developer-guide/release/new-plugin/),
[naming](https://krew.sigs.k8s.io/docs/developer-guide/develop/naming-guide/),
[manifest](https://krew.sigs.k8s.io/docs/developer-guide/plugin-manifest/).

### Can it be refused?

- **Stars or age: no written rule.** The
  [README](https://github.com/kubernetes-sigs/krew-index#submitting-new-plugins)
  says plugins are decided case by case. The prompt of the maintainer's
  [review bot](https://github.com/ahmetb/krew-review-agent/blob/master/cmd/agent/SYSTEM_PROMPT.md)
  does not mention stars either. New plugins are merged every week.
- **The name: yes, this is the main risk.** See below.
- **Overlap: they will ask.** The bot lists similar plugins and holds the pull
  request until you explain the difference.
- **Time.** A human has to approve every new plugin. Recent ones took between
  two hours and seven weeks. They ask you not to tag maintainers.

### The name

`investigate` is free. No plugin has that name today. But the naming guide says
that names should not be generic verbs, and that a name should say what it acts
on. A maintainer has held a pull request for this reason
([example](https://github.com/kubernetes-sigs/krew-index/pull/4555)). On the
other side, `triage` was accepted in
[November 2025](https://github.com/kubernetes-sigs/krew-index/pull/5010), and it
is just as broad.

Recommendation: submit `investigate`, because users already type it with the
Homebrew install. If a reviewer objects, do not argue. Switch to `kubetective`.
It is unique, and `kubescape`, `kubetail` and `kubesplaining` show that a
product name that starts with "kube" is accepted. The guide only rules out
the prefixes `kube-` and `kubernetes-`.

To switch, rename the file to `kubetective.yaml`, set `metadata.name` to
`kubetective`, and use `kubetective` in `files.from` and `bin`. Users then run
`kubectl kubetective investigate deployment/checkout`. No new release is needed,
because both binaries are in every archive.

### Prepare the manifest

The template is [hack/krew/investigate.yaml](../hack/krew/investigate.yaml). The
script fills in the version and the four sha256 values from the release
checksums. It stops if a value is missing.

```sh
mkdir -p ~/krew-submit && cd ~/krew-submit
gh release download v1.1.0 -R GlediLami/kubetective -p '*_checksums.txt'
~/projects/kubetective/hack/krew/fill-sha256.sh v1.1.0 kubetective_1.1.0_checksums.txt > investigate.yaml
```

### Test it

Install Krew first
([steps](https://krew.sigs.k8s.io/docs/user-guide/setup/install/)).

```sh
kubectl krew install --manifest=investigate.yaml
kubectl investigate --help
kubectl krew uninstall investigate

# the check that krew-index runs in CI. It installs all four platforms.
go install sigs.k8s.io/krew/cmd/validate-krew-manifest@latest
validate-krew-manifest -manifest investigate.yaml
```

This was run with the v1.0.3 release and Krew v0.5.0. All four platforms
installed and `kubectl investigate --help` worked. v1.1.0 does not exist yet, so
run it again after the release.

### Checklist

- [ ] The tag is a full release, not a pre-release.
- [ ] The archive has a LICENSE and the manifest installs it (it does).
- [ ] `shortDescription` has at most 50 characters and does not say "plugin" or
      "Kubernetes" (it has 42).
- [ ] `description` has no usage examples (it has none).
- [ ] The pull request changes exactly one file.
- [ ] The Kubernetes CLA is signed. A bot posts the link on your first pull
      request. The email of the commit must belong to your GitHub account.
- [ ] `kubectl investigate --help` shows `kubectl investigate` and not
      `kubetective investigate`. This is a
      [best practice](https://krew.sigs.k8s.io/docs/developer-guide/develop/best-practices/#help-messages),
      and a maintainer asked for it in
      [a similar review](https://github.com/kubernetes-sigs/krew-index/pull/4892).

### Open the pull request

```sh
gh repo fork kubernetes-sigs/krew-index --clone
cd krew-index
git checkout -b add-investigate
cp ~/krew-submit/investigate.yaml plugins/
git add plugins/investigate.yaml
git commit -m "Add new plugin: investigate"
git push -u origin add-investigate
gh pr create --repo kubernetes-sigs/krew-index --title "Add new plugin: investigate" --body-file pr.md
```

Text for `pr.md`. Try the other plugins yourself before you send it, because
the comparison below is based on their descriptions:

```markdown
Adds `investigate` from https://github.com/GlediLami/kubetective (Apache-2.0). I am the author.

It takes a pod, workload, service or namespace, ranks the possible causes of a
failure, and prints the evidence and points behind each one. It is read-only and
needs no AI model.

How it differs from plugins in the index:

- `triage` collects status, events and logs for the user to read. This one ranks causes.
- `crashloop` and `kurt` cover restarts. This one also covers scheduling, image pulls,
  volumes, probes, missing Secrets and ConfigMaps, and broken upstream services.
- `why-pending` covers Pending pods in more depth. This one covers more kinds of failure.
- `why-fail` classifies one pod. This one also reads Git, Flux and Argo CD and can name
  the commit that came right before the failure.

Tested with `validate-krew-manifest` on all four platforms.
```

### Later releases

[krew-release-bot](https://github.com/rajatjindal/krew-release-bot) opens the
update pull request for every release, and simple version bumps are merged
without a person. It needs no secrets. The first version must be submitted by
hand, as above.

After the first merge:

1. Add a `.krew.yaml` in the root of this repository. It is the same manifest with
   `version: {{ .TagName }}`, and in each platform this line in place of `uri`
   and `sha256`:

   ```yaml
       {{addURIAndSha "https://github.com/GlediLami/kubetective/releases/download/{{ .TagName }}/kubetective_{{ slice .TagName 1 }}_linux_amd64.tar.gz" .TagName }}
   ```

   Our file names have the version without the `v`, so `slice` cuts it off. This
   was not tested. Test it with the `template` command in the bot's README.
2. Add a step after goreleaser in `.github/workflows/release.yml`, pinned to a
   commit like any third-party action:
   `uses: rajatjindal/krew-release-bot@v0.0.50`.

### If it is refused

Krew can install from any Git repository with a `plugins/` folder
([custom indexes](https://krew.sigs.k8s.io/docs/developer-guide/custom-indexes/)).
The next entry is such an index.

## Other lists

| List | Fits now? | Steps |
|---|---|---|
| [ishantanu/awesome-kubectl-plugins](https://github.com/ishantanu/awesome-kubectl-plugins) | Yes. Active, last merge 2026-12-15, and also a Krew index | One pull request with a row at the end of the table in the README and `plugins/investigate.yaml` |
| [ramitsurana/awesome-kubernetes](https://github.com/ramitsurana/awesome-kubernetes) | Not yet. It [asks for](https://github.com/ramitsurana/awesome-kubernetes/blob/master/PULL_REQUEST_TEMPLATE.md) 25 stars and 3 contributors. On 2026-12-29 we have 26 stars and 2 contributors | Wait for a third contributor |
| [tomhuang12/awesome-k8s-resources](https://github.com/tomhuang12/awesome-k8s-resources) | Low value now. Last merge in May 2025, 76 open pull requests. 50 stars is a guideline, not a rule | "Testing and Troubleshooting", alphabetical |
| [nubenetes/awesome-kubernetes](https://github.com/nubenetes/awesome-kubernetes) | Unclear. The README has no steps for contributors | Skip |
| [Official MCP Registry](https://registry.modelcontextprotocol.io/v0/servers?search=kubetective) | Done, v1.0.3 is listed | Publish again at each release, see [RELEASING.md](../RELEASING.md) |

Row for awesome-kubectl-plugins. The next free number was 116:

```markdown
| 116  | [kubectl investigate](https://github.com/GlediLami/kubetective) | Investigates a failing workload: ranks the possible causes with the evidence behind each one, and can name the commit that came right before | Debugging | [![GitHub stars](https://img.shields.io/github/stars/GlediLami/kubetective)](https://github.com/GlediLami/kubetective/stargazers) |
```

## The article

[docs/articles/oomkill-to-commit.md](articles/oomkill-to-commit.md) is ready for
dev.to. The same text is on the
[site](https://gledilami.github.io/kubetective/articles/oomkill-to-commit/),
which is the canonical address.

1. Read it and change what does not sound like you. It says "I" in your name.
   Run the replay command in it and check the numbers.
2. Publish the site first, so the canonical URL exists.
3. On dev.to, paste the whole file with its header. The header has
   `published: false`, so it starts as a draft. `canonical_url` tells Google
   which copy is the original. `ai_disclosure_level: some_ai` is there because
   the draft was written with AI. Keep it true. The fields are listed in the
   [editor guide](https://dev.to/p/editor_guide).
4. On Hacker News, submit the URL of the site with the title of the article.
   Do not use "Show HN" for it. Blog posts are
   [not allowed there](https://news.ycombinator.com/showhn.html). A Show HN fits
   the tool itself, linked to the repository, when v1.1.0 is out and you have
   time to answer comments that day.
5. Read the self-promotion rules of a subreddit before you post there.
