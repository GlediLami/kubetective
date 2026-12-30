# Security Policy

## Reporting a vulnerability

Please report security issues **privately** - do not open a public issue.

Email the maintainers at the address listed in the repository description /
maintainer profile, or use GitHub's private vulnerability reporting
("Report a vulnerability" button on the repository's Security tab).

Please include:

- the affected version,
- a description of the issue and its impact,
- reproduction steps (a scenario record or kubeconfig-less repro is ideal).

You will receive an acknowledgement within 48 hours and a fix plan as soon
as we can assess the issue.

## Security model

KubeTective is designed to be safe to run in production clusters. The invariants:

- **Read-only investigations.** The pipeline never mutates the cluster.
  Remediation actions (rollback, restart) are preview-only by default and
  require an explicit human approval flag (`--apply <id> --yes`); every apply
  is written to an audit record.
- **The collector boundary.** Raw data (log lines, annotations, secrets)
  never crosses into the analysis layer; analyzers only see normalized
  observations.
- **ConfigMaps and Secrets.** Secrets are never read. The ConfigMaps of the
  workload under investigation, and of failing pods next to it, are read to find service names in them. The report keeps the name of the
  ConfigMap, the key and the service, never the value. The rule can be removed from
  [rbac.yaml](deploy/rbac.yaml). Nothing else needs it.
- **Webhook configurations.** Only the rules, the Service and the expiry of the CA
  certificate are used. The certificate is public. It is never printed or recorded.
- **Write access is a separate file.** [rbac.yaml](deploy/rbac.yaml) and
  [rbac-namespace.yaml](deploy/rbac-namespace.yaml) only read. The verbs for `--apply` are in
  [rbac-actions.yaml](deploy/rbac-actions.yaml). Up to v1.6 they were in `rbac.yaml`.
- **Your own rules** are data. They cannot run commands or make requests.
- **The LLM boundary.** The optional LLM receives only a short digest:
  causes, score lines and changes. It gets no log lines and no kubeconfig. A cause
  that quotes the log is sent without the quote. Causes can also
  quote a cluster message, so the text first goes through a filter that removes
  secrets, addresses and hosts. A filter can miss things. Use a local model if that
  matters. Its output is
  validated strict JSON and can never change scores, assert causation, or
  propose actions. This boundary is regression-tested.
- **The replay boundary.** Incident records are treated as untrusted input:
  replaying a malicious record cannot produce cluster mutations.
- **Calibration honesty.** A fitted confidence temperature is adopted only
  when the benchmark can justify one - the suite must contain incorrect
  predictions, the fit must sit inside its search grid, and it must beat the
  default out-of-sample. It currently does not, and the engine says so in
  every report rather than showing a number it cannot support.
- **No credentials in facts.** Passwords in URLs, tokens, keys and private keys
  in messages, events and log lines are taken out when a fact is made. So they
  are in no record, no API or MCP answer and no report. This goes by patterns,
  so an unusual format can get through.
- **Text from the cluster is shown and not run.** Escape sequences and marks
  that turn text around are taken out of everything that a command prints as
  text. JSON keeps them in the escaped form.
- **Redaction before sharing.** A recording captures a real cluster.
  `kubetective sanitize` pseudonymises identifiers and scrubs free text
  before a record leaves the machine, and a gate asserts the verdict survives
  redaction unchanged.

## Verifying a release

Releases are signed **keyless** with [cosign](https://github.com/sigstore/cosign):
the release workflow's GitHub OIDC token is exchanged with Fulcio for a
short-lived certificate, and the signature is recorded in the Rekor
transparency log. There is no long-lived private key, and no public key you
have to obtain from us - the signature is bound to the workflow identity, which
you can check independently.

Set the version you are verifying:

```sh
VERSION=v1.7.0
REPO=GlediLami/kubetective
IDENTITY="^https://github\.com/${REPO}/\.github/workflows/release\.yml@refs/tags/"
ISSUER="https://token.actions.githubusercontent.com"
```

**1. Verify the checksum manifest.** One signature covers the whole release:
`checksums.txt` lists every artifact by digest.

```sh
gh release download "$VERSION" --repo "$REPO" --pattern '*checksums.txt*'
SUMS=$(ls *_checksums.txt)          # e.g. kubetective_1.0.1_checksums.txt

cosign verify-blob "$SUMS" \
  --signature "$SUMS.sig" \
  --certificate "$SUMS.pem" \
  --certificate-identity-regexp "$IDENTITY" \
  --certificate-oidc-issuer "$ISSUER"
```

Expected output is `Verified OK`. The certificate binds the signature to the
workflow that produced it:

```
Subject: https://github.com/GlediLami/kubetective/.github/workflows/release.yml@refs/tags/v1.0.1
Issuer:  https://token.actions.githubusercontent.com
```

**2. Check your download against the signed manifest.**

```sh
gh release download "$VERSION" --repo "$REPO" --pattern '*linux_amd64.tar.gz'
sha256sum --check --ignore-missing "$SUMS"
```

**3. Verify the container image** (signed by digest, so a retagged image fails):

The image is tagged without the leading `v`:

```sh
cosign verify "ghcr.io/gledilami/kubetective:${VERSION#v}" \
  --certificate-identity-regexp "$IDENTITY" \
  --certificate-oidc-issuer "$ISSUER"
```

**4. Read the SBOM.** Every archive ships an SPDX 2.3 SBOM generated by syft:

```sh
gh release download "$VERSION" --repo "$REPO" --pattern '*.sbom.json'
```

If step 1 fails, do not install the release - open a security report instead.

The `verify` job in `.github/workflows/release.yml` runs exactly these checks
against the published artifacts on every release, fetching them fresh rather
than reusing anything from the build. A release that cannot be verified fails
its own pipeline.

## Supported versions

The latest release on the `main` branch. Security fixes land in the newest
tagged release.
