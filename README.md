# acr-promoter

**Promote container images from one Azure Container Registry to another, across Microsoft Entra tenants, with no stored secrets.**

acr-promoter runs on a schedule in Kubernetes, finds every tag in a source
registry that the destination registry does not have yet, and copies it by
digest. It authenticates to both registries with federated identities, so no
password, client secret or certificate exists anywhere. An optional signature
gate copies only images that carry a valid cosign signature and, if you want,
signed provenance from the right branch.

It ships as one static binary, a distroless container image, a Helm chart,
and Terraform modules or a Crossplane chart for its identities, and it is
configured entirely through a file, environment variables or flags.

- [Why](#why)
- [How it works](#how-it-works)
- [Authentication across tenants](#authentication-across-tenants)
- [Quick start](#quick-start)
- [What gets promoted](#what-gets-promoted)
- [Configuration](#configuration)
- [Helm chart](#helm-chart)
- [Terraform](#terraform)
- [Crossplane](#crossplane)
- [Signature gate](#signature-gate)
- [Operations](#operations)
- [Troubleshooting](#troubleshooting)
- [Security model](#security-model)
- [Alternatives](#alternatives)
- [Development](#development)

## Why

Many organizations keep development and production in separate Entra
tenants. Images are built and tested in the development tenant's registry
and must reach the production tenant's registry, but:

- A managed identity cannot be granted roles in another tenant, and a service
  principal secret that crosses the boundary has to be stored, rotated and
  protected.
- `az acr login` and `az acr import` look the registry up through Azure
  Resource Manager, which fails for an identity that holds only `AcrPull` on
  the source registry and no subscription roles.
- Copy scripts built around the Azure CLI and skopeo work, but they are hard
  to configure per organization, hard to observe, and easy to get subtly
  wrong (pagination, multi-architecture images, Helm chart artifacts, token
  expiry).

acr-promoter solves this one problem well: a scheduled, idempotent,
observable promotion between two registries in two tenants, with the least
privilege each side allows.

## How it works

```mermaid
flowchart LR
  subgraph tenantA["Source tenant"]
    entraA["Microsoft Entra ID"]
    app["App registration<br/>federated credential<br/>AcrPull only"]
    src[("Source ACR<br/>example-dev.azurecr.io")]
  end

  subgraph tenantB["Destination tenant"]
    subgraph aks["AKS cluster (OIDC issuer + workload identity)"]
      job["CronJob pod<br/>acr-promoter<br/>projected service account token"]
    end
    entraB["Microsoft Entra ID"]
    mi["User-assigned managed identity<br/>federated credential<br/>AcrPush"]
    dst[("Destination ACR<br/>example-prod.azurecr.io")]
  end

  job -- "client assertion (SA token)" --> entraA
  entraA -.-|trusts| app
  job -- "workload identity (SA token)" --> entraB
  entraB -.-|trusts| mi
  job -- "token exchange, list, pull by digest" --> src
  job -- "token exchange, push by digest" --> dst
```

Every run:

1. Obtains a registry token for each side (see below).
2. Lists every repository in the source catalog and applies the repository
   filters.
3. For each repository, lists the source and destination tags and applies the
   tag filters. Both listings follow pagination to the end.
4. For each tag, decides whether to copy or skip (see
   [What gets promoted](#what-gets-promoted)), asks the signature gate if it
   is enabled, and copies the manifest by digest with everything it
   references: layers, configs and, for a multi-architecture index, every
   platform manifest.
5. Logs one line per image, one line per repository and a summary, and exits
   with a code that says whether anything failed.

Repositories and images are processed in parallel up to a configurable bound.

## Authentication across tenants

Both identities are federated with the cluster's OIDC issuer and trust the
same Kubernetes service account. The Azure Workload Identity webhook projects
a short-lived service account token into the pod; acr-promoter presents that
token to two different tenants.

```mermaid
sequenceDiagram
  autonumber
  participant Pod as acr-promoter pod
  participant EB as Entra ID (destination tenant)
  participant EA as Entra ID (source tenant)
  participant D as Destination ACR
  participant S as Source ACR

  Note over Pod: Kubelet projects a service account token<br/>(audience api://AzureADTokenExchange)
  Pod->>EB: Workload identity: SA token for the managed identity
  EB-->>Pod: Entra access token (destination tenant)
  Pod->>D: POST /oauth2/exchange (Entra token)
  D-->>Pod: ACR refresh token
  Pod->>EA: Client assertion: SA token for the app registration
  EA-->>Pod: Entra access token (source tenant)
  Pod->>S: POST /oauth2/exchange (Entra token)
  S-->>Pod: ACR refresh token
  loop per repository and operation
    Pod->>S: POST /oauth2/token (refresh token, scope repository:team/app:pull)
    S-->>Pod: short-lived access token
    Pod->>D: POST /oauth2/token (refresh token, scope repository:team/app:push,pull)
    D-->>Pod: short-lived access token
  end
```

- **Destination, local tenant.** The pod runs as a user-assigned managed
  identity through Azure Workload Identity (`WorkloadIdentityCredential` in
  the Azure SDK for Go). The identity has `AcrPush` on the destination
  registry.
- **Source, other tenant.** An app registration in the source tenant has a
  federated credential that trusts the cluster's OIDC issuer and the
  promoter's service account. acr-promoter presents the projected token as a
  client assertion (`ClientAssertionCredential`), re-reading the file each
  time so kubelet rotation is honored. The app registration has `AcrPull` on
  the source registry and no Azure Resource Manager roles at all.
- **No ARM.** Because the source identity cannot read the subscription,
  acr-promoter never asks Resource Manager where the registry is. It trades
  the Entra token for an ACR refresh token at the registry's own
  `/oauth2/exchange` endpoint and lets the registry client request
  scope-limited access tokens from `/oauth2/token` as it goes. Refresh tokens
  are cached and renewed before they expire, so long runs keep working.

The Entra scope requested before the exchange is the cloud's Resource Manager
scope by default (requesting it needs no role assignment). Override it with
`azure.tokenScope` if your registries require a different audience.

## Quick start

### Prerequisites

- An AKS cluster (or any cluster with Azure Workload Identity) with the OIDC
  issuer and workload identity enabled:
  `az aks update -g <rg> -n <cluster> --enable-oidc-issuer --enable-workload-identity`
- A source registry (for example `example-dev.azurecr.io`) in tenant A and a
  destination registry (for example `example-prod.azurecr.io`) in tenant B.
- Rights to create an app registration and assign roles in tenant A, and to
  create a managed identity and assign roles in tenant B.
- Terraform 1.6+ and Helm 3 (or Crossplane instead of Terraform: see
  [Crossplane](#crossplane)).

### 1. Create the identities

```sh
cd terraform/examples/complete
cp terraform.tfvars.example terraform.tfvars   # fill in tenants, subscriptions and names
terraform init
terraform apply
terraform output -json helm_values > ../../../promoter-values.json
cd ../../..
```

This creates the managed identity and its federated credential with
`AcrPush` in the destination tenant, and the app registration, its federated
credential and `AcrPull` in the source tenant. See [Terraform](#terraform),
or [Crossplane](#crossplane) to create the same identities with Crossplane.

### 2. Install the chart (dry run)

```sh
helm install acr-promoter ./charts/acr-promoter \
  --namespace acr-promoter --create-namespace \
  -f promoter-values.json
```

A first install runs in dry-run mode. Start a run instead of waiting for the
schedule, and read what it would do:

```sh
kubectl -n acr-promoter create job --from=cronjob/acr-promoter acr-promoter-first-run
kubectl -n acr-promoter logs -f job/acr-promoter-first-run
```

### 3. Turn it on

```sh
helm upgrade acr-promoter ./charts/acr-promoter -n acr-promoter \
  --reuse-values --set config.dryRun=false
```

From now on, every 15 minutes, new tags in the source appear in the
destination.

### Try it locally

The repository includes two local zot registries for experiments and the
end-to-end test. The `static` and `anonymous` modes stand in for Azure:

```sh
make build e2e-up
crane copy --insecure alpine:3.20 127.0.0.1:5101/team/alpine:3.20   # any OCI image will do
ACR_PROMOTER_DESTINATION_PASSWORD=promoter-e2e ./bin/acr-promoter \
  --source-registry 127.0.0.1:5101 --source-auth anonymous --source-insecure \
  --destination-registry 127.0.0.1:5102 --destination-auth static \
  --destination-username promoter --destination-insecure
make e2e-down
```

## What gets promoted

For each source tag that passes the filters:

| Destination has the tag? | `compare` | `force` | Digests | Result |
|---|---|---|---|---|
| no | any | any | | **copy** (`reason=new`) |
| yes | `tag` | off | not looked up | skip (`reason=exists`) |
| yes | `digest` | off | equal | skip (`reason=up-to-date`) |
| yes | `digest` | off | differ | skip and **warn** (`reason=differs`) |
| yes | any | on | equal | skip (`reason=up-to-date`) |
| yes | any | on | differ | **copy** (`reason=force`) |

- **By digest.** The source tag is resolved to a digest once, and that exact
  manifest is copied. The destination ends up with the same digest as the
  source, so signatures and deployment pins stay valid.
- **`compare: tag`** (the default) treats any existing destination tag as
  done, which needs no request per tag. This matches registries where tags
  are immutable by convention. **`compare: digest`** checks each existing
  tag's digest in both registries and reports drift; it costs two `HEAD`
  requests per existing tag per run.
- **Multi-architecture images** are copied as the original index with every
  platform manifest, keeping the index digest.
- **Artifacts** that are not container images, such as Helm charts stored as
  OCI artifacts, are copied the same way.
- **Dry run** makes every decision, including the gate's, and logs
  `would copy` instead of writing.
- **Repository prefix.** `destination.repositoryPrefix: released/` promotes
  `team/app` to `released/team/app`.
- **Filters** apply to repository names and tags. A pattern is a glob (`*`
  stays within one path segment, `**` crosses segments, `?` and `[...]` as
  usual, matched against the whole name) or, prefixed with `regex:`, an RE2
  regular expression (unanchored; use `^` and `$`). A name is selected when
  it matches an include pattern (or the include list is empty) and no exclude
  pattern. `acr/tasks**` is excluded by default because ACR Tasks keep run
  logs there.

## Configuration

Settings come from a YAML file, `ACR_PROMOTER_*` environment variables and
command-line flags. **Flags override environment variables, which override
the file, which overrides the defaults.** An empty environment variable
counts as unset. The configuration is validated at startup, and every
problem is reported at once:

```text
configuration error:
  - source.clientId is required for auth "federated-app": the client ID of the app registration in the source tenant
  - compare must be "tag" or "digest", got "name"
```

Point at a file with `--config` or `ACR_PROMOTER_CONFIG`. A complete example
is in [`examples/config.yaml`](examples/config.yaml). `--print-config` prints
the effective configuration with secrets redacted and exits, which is handy
for checking precedence. Lists given as environment variables or flags are
comma-separated.

### Authentication modes

| `auth` | For | Needs |
|---|---|---|
| `federated-app` | An app registration in another tenant (default for the source) | `tenantId`, `clientId`, `tokenFile` (defaults to `$AZURE_FEDERATED_TOKEN_FILE`) |
| `workload-identity` | The pod's own workload identity (default for the destination) | `clientId`, `tenantId`, `tokenFile`, each defaulting to the `AZURE_*` variables the webhook injects |
| `azure-default` | Running on a workstation with `az login`, or any Azure SDK default credential | optional `tenantId` |
| `static` | Local testing and non-Azure registries | `username` and `password` or `passwordFile` |
| `anonymous` | Public or local registries | nothing |

### Reference

| Key | Flag | Environment variable | Default | Description |
|---|---|---|---|---|
| `source.registry` | `--source-registry` | `ACR_PROMOTER_SOURCE_REGISTRY` |  | login server of the source registry, e.g. example-dev.azurecr.io |
| `source.auth` | `--source-auth` | `ACR_PROMOTER_SOURCE_AUTH` | `federated-app` | authentication mode (see above) |
| `source.tenantId` | `--source-tenant-id` | `ACR_PROMOTER_SOURCE_TENANT_ID` |  | Entra tenant ID for the source registry |
| `source.clientId` | `--source-client-id` | `ACR_PROMOTER_SOURCE_CLIENT_ID` |  | client ID of the identity used for the source registry |
| `source.tokenFile` | `--source-token-file` | `ACR_PROMOTER_SOURCE_TOKEN_FILE` | `$AZURE_FEDERATED_TOKEN_FILE` | projected service account token file |
| `source.username` | `--source-username` | `ACR_PROMOTER_SOURCE_USERNAME` |  | username for static auth |
| `source.password` | `--source-password` | `ACR_PROMOTER_SOURCE_PASSWORD` |  | password for static auth (prefer the environment variable or passwordFile) |
| `source.passwordFile` | `--source-password-file` | `ACR_PROMOTER_SOURCE_PASSWORD_FILE` |  | file containing the password for static auth |
| `source.insecure` | `--source-insecure` | `ACR_PROMOTER_SOURCE_INSECURE` | `false` | use plain HTTP (local testing only) |
| `destination.registry` | `--destination-registry` | `ACR_PROMOTER_DESTINATION_REGISTRY` |  | login server of the destination registry, e.g. example-prod.azurecr.io |
| `destination.auth` | `--destination-auth` | `ACR_PROMOTER_DESTINATION_AUTH` | `workload-identity` | authentication mode (see above) |
| `destination.tenantId` | `--destination-tenant-id` | `ACR_PROMOTER_DESTINATION_TENANT_ID` | `$AZURE_TENANT_ID` | Entra tenant ID for the destination registry |
| `destination.clientId` | `--destination-client-id` | `ACR_PROMOTER_DESTINATION_CLIENT_ID` | `$AZURE_CLIENT_ID` | client ID of the identity used for the destination registry |
| `destination.tokenFile` | `--destination-token-file` | `ACR_PROMOTER_DESTINATION_TOKEN_FILE` | `$AZURE_FEDERATED_TOKEN_FILE` | projected service account token file |
| `destination.username` | `--destination-username` | `ACR_PROMOTER_DESTINATION_USERNAME` |  | username for static auth |
| `destination.password` | `--destination-password` | `ACR_PROMOTER_DESTINATION_PASSWORD` |  | password for static auth (prefer the environment variable or passwordFile) |
| `destination.passwordFile` | `--destination-password-file` | `ACR_PROMOTER_DESTINATION_PASSWORD_FILE` |  | file containing the password for static auth |
| `destination.insecure` | `--destination-insecure` | `ACR_PROMOTER_DESTINATION_INSECURE` | `false` | use plain HTTP (local testing only) |
| `destination.repositoryPrefix` | `--destination-repository-prefix` | `ACR_PROMOTER_DESTINATION_REPOSITORY_PREFIX` |  | prefix added to repository names in the destination, e.g. mirror/ |
| `azure.cloud` | `--azure-cloud` | `ACR_PROMOTER_AZURE_CLOUD` | `AzurePublic` | Azure cloud: AzurePublic, AzureChina or AzureGovernment |
| `azure.tokenScope` | `--azure-token-scope` | `ACR_PROMOTER_AZURE_TOKEN_SCOPE` | Resource Manager | Entra scope requested before the registry token exchange |
| `repositories.include` | `--repositories-include` | `ACR_PROMOTER_REPOSITORIES_INCLUDE` | all | repositories to promote |
| `repositories.exclude` | `--repositories-exclude` | `ACR_PROMOTER_REPOSITORIES_EXCLUDE` | `acr/tasks**` | repositories to leave out |
| `tags.include` | `--tags-include` | `ACR_PROMOTER_TAGS_INCLUDE` | all | tags to promote |
| `tags.exclude` | `--tags-exclude` | `ACR_PROMOTER_TAGS_EXCLUDE` |  | tags to leave out |
| `dryRun` | `--dry-run` | `ACR_PROMOTER_DRY_RUN` | `false` (Helm: `true`) | report what would be copied without writing to the destination |
| `force` | `--force` | `ACR_PROMOTER_FORCE` | `false` | overwrite destination tags that point at a different digest |
| `compare` | `--compare` | `ACR_PROMOTER_COMPARE` | `tag` | when an existing destination tag counts as up to date: `tag` or `digest` |
| `concurrency` | `--concurrency` | `ACR_PROMOTER_CONCURRENCY` | `4` | repositories listed and images copied in parallel (1–256) |
| `retries` | `--retries` | `ACR_PROMOTER_RETRIES` | `3` | attempts for a failing registry request, with exponential backoff |
| `timeout` | `--timeout` | `ACR_PROMOTER_TIMEOUT` | `0` (none) | limit for the whole run, e.g. 30m |
| `log.format` | `--log-format` | `ACR_PROMOTER_LOG_FORMAT` | `text` | `text` or `json` |
| `log.level` | `--log-level` | `ACR_PROMOTER_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `log.skipped` | `--log-skipped` | `ACR_PROMOTER_LOG_SKIPPED` | `true` | write a line for each tag already in the destination |
| `gate.enabled` | `--gate-enabled` | `ACR_PROMOTER_GATE_ENABLED` | `false` | require a valid cosign signature before copying |
| `gate.key` | `--gate-key` | `ACR_PROMOTER_GATE_KEY` |  | PEM public key file for key-based verification |
| `gate.issuer` | `--gate-issuer` | `ACR_PROMOTER_GATE_ISSUER` |  | keyless: required certificate OIDC issuer |
| `gate.issuerRegexp` | `--gate-issuer-regexp` | `ACR_PROMOTER_GATE_ISSUER_REGEXP` |  | keyless: regular expression for the certificate OIDC issuer |
| `gate.identity` | `--gate-identity` | `ACR_PROMOTER_GATE_IDENTITY` |  | keyless: required certificate identity (subject) |
| `gate.identityRegexp` | `--gate-identity-regexp` | `ACR_PROMOTER_GATE_IDENTITY_REGEXP` |  | keyless: regular expression for the certificate identity |
| `gate.trustedRoot` | `--gate-trusted-root` | `ACR_PROMOTER_GATE_TRUSTED_ROOT` | public-good Sigstore | Sigstore `trusted_root.json` file |
| `gate.ignoreTlog` | `--gate-ignore-tlog` | `ACR_PROMOTER_GATE_IGNORE_TLOG` | `false` | key-based only: do not require a transparency log entry |
| `gate.provenance.required` | `--gate-provenance-required` | `ACR_PROMOTER_GATE_PROVENANCE_REQUIRED` | `false` | require a signed SLSA provenance attestation |
| `gate.provenance.sourceRef` | `--gate-provenance-source-ref` | `ACR_PROMOTER_GATE_PROVENANCE_SOURCE_REF` |  | source ref the provenance must record, e.g. refs/heads/main |
| `gate.provenance.sourceRepository` | `--gate-provenance-source-repository` | `ACR_PROMOTER_GATE_PROVENANCE_SOURCE_REPOSITORY` |  | source repository the provenance must record, e.g. https://github.com/contoso/app |
| `gate.failOnReject` | `--gate-fail-on-reject` | `ACR_PROMOTER_GATE_FAIL_ON_REJECT` | `false` | exit non-zero when the gate rejects an image |
| `gate.copySignatures` | `--gate-copy-signatures` | `ACR_PROMOTER_GATE_COPY_SIGNATURES` | `true` | copy signatures and attestations with each approved image |

Other flags: `--config`, `--print-config`, `--version`, `--help`.

## Helm chart

The chart in [`charts/acr-promoter`](charts/acr-promoter) installs a
CronJob, its ServiceAccount (annotated for Azure Workload Identity) and a
ConfigMap holding the promoter's configuration. Everything under `config` in
[`values.yaml`](charts/acr-promoter/values.yaml) is written verbatim to the
config file, so every option above can be set there.

| Value | Default | Purpose |
|---|---|---|
| `workloadIdentity.clientId` | | Client ID of the destination managed identity (required) |
| `config.source.registry`, `.tenantId`, `.clientId` | | Source registry and the app registration in its tenant (required) |
| `config.destination.registry` | | Destination registry (required) |
| `config.dryRun` | `true` | Dry run on first install |
| `schedule` | `*/15 * * * *` | How often to promote |
| `concurrencyPolicy` | `Forbid` | Never run two promotions at once |
| `activeDeadlineSeconds` | `3000` | Kill a run that hangs |
| `backoffLimit` | `0` | The next scheduled run is the retry |
| `gate.publicKey`, `gate.trustedRoot` | | Mounted for the signature gate; `config.gate.key` and `.trustedRoot` are set for you |
| `extraEnv`, `extraArgs` | | Override any option without editing `config` |
| `resources`, `nodeSelector`, `tolerations`, `affinity`, `priorityClassName` | | Scheduling |

The pod runs as a non-root user with a read-only root filesystem, no
capabilities and the `RuntimeDefault` seccomp profile. The chart refuses to
render without the required values and says which one is missing.

## Terraform

[`terraform/modules/destination`](terraform/modules/destination) (destination
tenant) creates:

- a user-assigned managed identity,
- a federated identity credential for
  `system:serviceaccount:<namespace>:<service account>` on the cluster's OIDC
  issuer, audience `api://AzureADTokenExchange`,
- `AcrPush` on the destination registry.

[`terraform/modules/source`](terraform/modules/source) (source tenant)
creates:

- an app registration and its service principal,
- a federated identity credential that trusts the same issuer and subject,
- `AcrPull` on the source registry, and nothing else.

For registries that use ABAC repository permissions, set
`role_definition_name` to `Container Registry Repository Writer` (destination)
or `Container Registry Repository Reader` plus
`additional_role_definition_names = ["Container Registry Repository Catalog Lister"]`
(source).

[`terraform/examples/complete`](terraform/examples/complete) configures one
provider per tenant, looks up the cluster and both registries, calls both
modules and outputs `helm_values` ready for `helm install -f`. The namespace
and service account names must match the Helm release (`acr-promoter` and
`acr-promoter` by default).

## Crossplane

For teams that manage Azure with Crossplane instead of Terraform, the chart
in [`charts/acr-promoter-identity-crossplane`](charts/acr-promoter-identity-crossplane)
renders the same identities as Crossplane managed resources from the Upbound
provider family:

- source tenant (`source.enabled`): an `Application`, its service principal
  (`Principal`) and a `FederatedIdentityCredential` from provider-azuread,
  and an `AcrPull` `RoleAssignment` on the source registry from
  provider-azure-authorization;
- destination tenant (`destination.enabled`): a `UserAssignedIdentity` and its
  `FederatedIdentityCredential` from provider-azure-managedidentity, and an
  `AcrPush` `RoleAssignment` on the destination registry.

Each side names the ProviderConfigs for its tenant, so one release can manage
both tenants, or each organization can install the half it has rights for.
The chart does not install Crossplane, the providers or the ProviderConfigs;
[`examples/crossplane`](examples/crossplane) has manifests for them that
authenticate the providers with workload identity and no secret.

```sh
helm install acr-promoter-identity ./charts/acr-promoter-identity-crossplane -n crossplane-system \
  --set oidcIssuerUrl=<cluster OIDC issuer URL> \
  --set source.registryId=<source registry resource ID> \
  --set destination.registryId=<destination registry resource ID> \
  --set destination.resourceGroupName=rg-acr-promoter \
  --set destination.location=westeurope
# when the identities are Ready, add the role assignments:
helm upgrade acr-promoter-identity ./charts/acr-promoter-identity-crossplane -n crossplane-system --reuse-values
```

Crossplane cannot pass a new principal's object ID into a role assignment,
so the role assignments come with the second `helm upgrade`, which reads the
IDs from the live resources (or set them as values for GitOps). The
resources' status then holds what the Terraform outputs give:
`workloadIdentity.clientId` is the managed identity's `clientId`, and
`config.source.clientId` and `config.source.tenantId` are the application's
`clientId` and the service principal's `applicationTenantId`. The
[chart's README](charts/acr-promoter-identity-crossplane/README.md) covers
the prerequisites, the provider identities' rights, the values and a script
that writes the acr-promoter values file.

## Signature gate

Off by default. When enabled, an image is copied only if:

1. it carries a cosign signature that verifies against your **public key**
   (`gate.key`), or a keyless signature whose certificate was issued by
   `gate.issuer` to `gate.identity` (exact values or `*Regexp` forms), and
2. if `gate.provenance.required` is set, it also carries a signed SLSA
   provenance attestation (v1 or v0.2) from the same key or identity that
   records `gate.provenance.sourceRef` and, if set,
   `gate.provenance.sourceRepository`. A short ref such as `main` also
   matches `refs/heads/main` and `refs/tags/main`.

Both cosign storage formats are understood: classic `sha256-<digest>.sig` and
`.att` tags, and Sigstore bundles attached as OCI referrers (the cosign v3
default). Signature payloads are checked against the image digest, so a
signature cannot be replayed onto another image.

Keyless verification checks the certificate chain and transparency log
against the Sigstore trusted root: the public-good instance through TUF by
default (cached under `$TUF_ROOT`), or your own `trusted_root.json` for a
private Sigstore deployment. Key-based verification also requires a
transparency log entry unless `gate.ignoreTlog` is set, for keys used without
Rekor.

```yaml
# Keyless: images signed by a GitHub Actions release workflow on main.
gate:
  enabled: true
  issuer: https://token.actions.githubusercontent.com
  identityRegexp: '^https://github\.com/contoso/[^/]+/\.github/workflows/release\.yml@refs/heads/main$'
  provenance:
    required: true
    sourceRef: refs/heads/main
```

With the gate on:

- **Rejected** images are logged with the reason and counted, and are tried
  again on the next run (so signing an image after the fact is enough). They
  do not fail the run unless `gate.failOnReject` is set.
- **Signatures travel with the image.** cosign's `.sig`, `.att` and `.sbom`
  tags and the image's OCI referrers are copied with each approved image, so
  the destination can verify it too (for example with an admission
  controller). The manifest is written by digest, then its signatures, and
  the tag last: a tag never appears in the destination without its
  signatures.
- cosign's attachment tags are not promoted as images in their own right.
- A registry outage during verification counts as a failure, not a
  rejection.

## Operations

### Output

Text format (the default for the binary) writes one line per event:

```text
2026-03-02T09:15:01Z INFO  acr-promoter version=v0.1.0 config=/etc/acr-promoter/config.yaml source=example-dev.azurecr.io source_auth=federated-app source_client_id=22222222-... source_tenant_id=11111111-... destination=example-prod.azurecr.io destination_auth=workload-identity destination_client_id=33333333-...
2026-03-02T09:15:02Z INFO  starting source=example-dev.azurecr.io destination=example-prod.azurecr.io repositories=12 listed=14 dryRun=false force=false gate=true
2026-03-02T09:15:03Z INFO  copied image=team-a/api:1.4.0 digest=sha256:9f2c... reason=new media_type=application/vnd.oci.image.index.v1+json signatures=2 duration=3.2s
2026-03-02T09:15:03Z WARN  rejected image=team-a/api:1.4.1-dirty digest=sha256:41aa... reason="no valid signature: no signatures found"
2026-03-02T09:15:04Z WARN  skipped image=team-b/web:2.0.0 digest=sha256:77d0... reason=differs destination_digest=sha256:0b13...
2026-03-02T09:15:04Z ERROR failed image=team-b/worker:3.1.0 digest=sha256:c3e8... step=push error="PUT https://example-prod.azurecr.io/v2/team-b/worker/manifests/3.1.0: DENIED: ..."
2026-03-02T09:15:04Z INFO  repository repository=team-a/api total=31 copied=1 skipped=29 rejected=1 failed=0
2026-03-02T09:15:09Z INFO  summary repositories=12 total=410 copied=3 skipped=404 rejected=1 failed=1 repository_errors=0 duration=8.1s dryRun=false
2026-03-02T09:15:09Z ERROR promotion finished with failures failed=1
```

`log.format: json` (the Helm default) writes the same events as JSON objects
with the same field names, ready for Log Analytics, Loki or any other log
store. The message (`msg`) of each event is stable:

| `msg` | Level | Meaning |
|---|---|---|
| `copied` | INFO | Copied; `reason` is `new` or `force` |
| `would copy` | INFO | Dry run: would have copied |
| `skipped` | INFO / WARN | Already present; WARN for `reason=differs`. INFO lines only with `log.skipped` |
| `rejected` | WARN | The gate refused the image; `reason` says why |
| `failed` | ERROR | The image could not be processed; `step` and `error` say where and why |
| `repository` | INFO | Per-repository counts |
| `repository failed` | ERROR | A repository could not be listed; counts as one failure |
| `summary` | INFO | Run totals |
| `authentication failed`, `promotion could not start`, `gate setup failed` | ERROR | Fatal, see exit codes |

### Exit codes

| Code | Meaning |
|---|---|
| `0` | Success: everything selected was copied, skipped or (unless `gate.failOnReject`) rejected |
| `1` | Partial failure: at least one image or repository failed, or the gate rejected an image with `gate.failOnReject` |
| `2` | Configuration error: nothing was attempted |
| `3` | Fatal: authentication failed or the source catalog could not be listed |

A failed Job therefore means something needs attention. Alert on failed Jobs
(for example `kube_job_status_failed` from kube-state-metrics) or on
`msg="failed"` log events, and on the absence of a recent `summary` event if
you want to catch a suspended or stuck schedule.

### Day-to-day

- **Run now:** `kubectl -n acr-promoter create job --from=cronjob/acr-promoter manual-$(date +%s)`
- **Pause:** `helm upgrade ... --reuse-values --set suspend=true`
- **Overwrite drifted tags once:** create a manual job and add `--force`
  through `extraArgs`, or run the binary with `--force` from a workstation
  using `azure-default` auth.
- **Throughput.** Image data streams through the pod; layers the destination
  already has are not uploaded again. Raise `concurrency` for many small
  images; keep it modest if ACR throttles (HTTP 429), which acr-promoter
  retries with backoff.
- **Cost of a quiet run.** With `compare: tag` a run that copies nothing makes
  about two listing requests per repository.

## Troubleshooting

| Symptom | Likely cause and fix |
|---|---|
| `AADSTS70021: No matching federated identity record found` | The federated credential's issuer or subject does not match the pod. Check the cluster's OIDC issuer URL and that the subject is `system:serviceaccount:<namespace>:<service account>` exactly as the chart creates it. |
| `AADSTS700016: Application ... was not found in the directory` | `source.clientId` or `source.tenantId` is wrong: the app registration must be in the source tenant. |
| `reading federated token file` / `tokenFile is required` | The pod lacks the workload identity label or the ServiceAccount lacks the client ID annotation, so the webhook did not project a token. Check `workloadIdentity.enabled` and `workloadIdentity.clientId`. |
| `registry token exchange ... HTTP 401` | The identity has no data-plane role on that registry, or the tenant ID is not the registry's tenant. Check the role assignment (`AcrPull` / `AcrPush`, or the ABAC repository roles). |
| `listing repositories ... UNAUTHORIZED` on an ABAC registry | Catalog listing needs `Container Registry Repository Catalog Lister` on ABAC-mode registries. Alternatively list only what you need with `repositories.include`. |
| Every tag shows `skipped reason=exists` but the destination content is old | The destination tags predate this tool and point at other digests. Run once with `compare: digest` to see the drift, then with `--force` if overwriting is intended. |
| `skipped reason=differs` warnings | The destination tag points at a different digest than the source. Someone pushed directly to the destination or a source tag was moved. Investigate, then use `force` if the source is authoritative. |
| `gate: loading Sigstore trusted root` | The pod cannot reach the public Sigstore TUF repository. Allow egress to it, or supply `gate.trustedRoot`. |
| `rejected ... no valid signature` for images you signed | The signature was made with a different key or identity, or for a different digest (for example the per-platform manifest rather than the index). Verify with `cosign verify` against the same reference and settings. |
| Exit code `2` | Read the `configuration error` list; `--print-config` shows how the layers combined. |

Set `log.level: debug` for more detail.

## Security model

- **No secrets.** Neither tenant holds a password, client secret or
  certificate for the promoter. Both identities trust a short-lived token
  that the kubelet issues to one service account in one namespace of one
  cluster. Deleting the federated credential revokes access immediately.
- **Least privilege.** The source app registration has `AcrPull` on one
  registry and no Resource Manager roles. The destination identity has
  `AcrPush` on one registry. Neither can delete images: `AcrPush` cannot
  delete, and acr-promoter never deletes.
- **Blast radius.** Whoever controls the promoter's service account can read
  the source registry and write to the destination registry, and nothing
  else. Keep the namespace restricted. With the signature gate on, a
  compromised source registry cannot get unsigned or wrongly signed images
  promoted.
- **Tokens stay in memory.** Entra and ACR tokens are never written to disk
  or logged. Client and tenant IDs are logged because they are identifiers,
  not credentials, and they are what you need to debug role assignments.
- **Hardened runtime.** One static binary in a distroless image, non-root
  (UID 65532), read-only root filesystem, all capabilities dropped,
  `RuntimeDefault` seccomp.
- **Integrity.** Images are copied by digest and keep their digest. Pagination
  links from a registry are followed only on the same host.

## Alternatives

| | acr-promoter | `az acr import` | ACR Tasks | skopeo sync |
|---|---|---|---|---|
| Runs as | CronJob in your cluster | CLI or pipeline step | Azure-hosted task, optionally on a timer | CLI, container or CronJob |
| Cross-tenant without secrets | Yes (workload identity + federated app) | No: a cross-tenant source needs credentials (a service principal secret or registry token) | No: credentials for the other tenant's registry must be stored, for example in Key Vault | No built-in Entra token exchange: needs a wrapper that obtains and refreshes tokens |
| Source permissions | `AcrPull` only | Credentials for the source; `importImage` permission on the destination | Depends on the task | Pull credentials |
| Finds new tags by itself | Yes | No, per image | If you script it | Yes |
| Data path | Through the pod | Server-side: no data through the client | Server-side or task agent | Through the client |
| Multi-arch and artifacts | Yes, digest kept | Yes | Yes | Yes |
| Signature gate | Built in (cosign, keyless or key, provenance) | No | Scriptable | Can preserve signatures; verification is separate |
| Registry support | Any OCI registry; Entra token exchange for ACR | ACR destination | ACR | Many registry types and transports |

- **`az acr import`** is the right tool for a one-off copy or a pipeline step
  that knows exactly which image to move, and its server-side copy is faster
  for large images. It does not discover what is missing, and across tenants
  it needs stored credentials.
- **ACR Tasks** can run imports or scripts on a schedule inside Azure, with no
  cluster. Authenticating to a registry in another tenant still needs stored
  credentials.
- **skopeo sync** is a mature, general-purpose mirroring tool with broad
  transport support. It is a good choice when both registries accept static
  credentials or when you already maintain the token plumbing around it.
- acr-promoter is narrower than all three: a scheduled, cross-tenant,
  credential-free promotion with policy and clear output, packaged so that it
  works without modification.

## Development

```sh
make build        # static binary in bin/
make test         # unit tests with the race detector
make tools lint   # golangci-lint
make e2e          # end-to-end test against two local zot registries (Docker)
make image        # container image
make helm-lint helm-test tf-validate
make crossplane-kind   # Crossplane chart against the provider CRDs in a kind cluster (Docker)
```

| Path | Contents |
|---|---|
| `cmd/acr-promoter` | Entry point |
| `internal/config` | Configuration loading, precedence and validation |
| `internal/auth` | Entra credentials and the ACR token exchange |
| `internal/registry` | Registry client: paginated listing, digest copies, referrers |
| `internal/plan` | Copy and skip rules |
| `internal/gate` | Signature and provenance verification |
| `internal/promote` | The promotion engine and its output |
| `test/e2e` | End-to-end test and local registries |
| `test/helm` | Render tests and the CRD check for the Crossplane chart |
| `charts/acr-promoter` | Helm chart |
| `charts/acr-promoter-identity-crossplane` | Helm chart that creates the identities with Crossplane |
| `terraform` | Terraform modules and a complete example |
| `examples/crossplane` | Crossplane providers and ProviderConfigs for the identity chart |

Azure is reached only through `internal/auth`; tests use the `static` and
`anonymous` modes, in-memory registries and real zot registries, so no Azure
account is needed to work on acr-promoter.

## License

acr-promoter is licensed under the [Apache License 2.0](LICENSE).
