# acr-promoter-identity-crossplane Helm chart

Creates the cross-tenant identities [acr-promoter](../../README.md) needs as
[Crossplane](https://www.crossplane.io/) managed resources, for teams that
manage Azure through Crossplane rather than Terraform. It is an alternative
to the [Terraform modules](../../terraform) and creates the same Azure and
Entra ID resources. No secret is created.

| Side | Value | Tenant | Managed resources | Terraform equivalent |
|---|---|---|---|---|
| Source | `source.enabled` | The source registry's tenant | `Application`, `Principal` (service principal), `FederatedIdentityCredential` (provider-azuread); `RoleAssignment` with `AcrPull` on the source registry (provider-azure-authorization) | [`modules/source`](../../terraform/modules/source) |
| Destination | `destination.enabled` | The cluster's tenant | `UserAssignedIdentity`, `FederatedIdentityCredential` (provider-azure-managedidentity); `RoleAssignment` with `AcrPush` on the destination registry (provider-azure-authorization) | [`modules/destination`](../../terraform/modules/destination) |

Both federated credentials trust the cluster's OIDC issuer, the subject
`system:serviceaccount:<namespace>:<service account>` of the acr-promoter
release and the audience `api://AzureADTokenExchange`, exactly as the
Terraform modules do. Enable one side or both: each side reaches its tenant
through its own ProviderConfigs, so one release can manage both tenants, or
each organization can install the half it has rights for.

## Prerequisites

The chart renders managed resources only. It does not install Crossplane,
the providers or their ProviderConfigs.

1. **Crossplane v2** in the cluster that will run the managed resources (it
   need not be the cluster that runs acr-promoter). With `apiScope: cluster`
   the chart renders the legacy cluster-scoped resources instead, for
   Crossplane v1 or clusters that keep using them.
2. **The Upbound providers** `provider-azuread` (v2.3.0 or later),
   `provider-azure-managedidentity` and `provider-azure-authorization` (v2.0.0
   or later); `provider-family-azure` is installed with them as a dependency.
   Install only the ones your side needs: the source side uses
   provider-azuread and provider-azure-authorization, the destination side
   provider-azure-managedidentity and provider-azure-authorization.
   [`examples/crossplane/providers.yaml`](../../examples/crossplane/providers.yaml)
   installs all three, each running as a fixed service account with Azure
   Workload Identity.
3. **An identity per tenant for the providers**, and ProviderConfigs that use
   it. [`examples/crossplane/providerconfigs.yaml`](../../examples/crossplane/providerconfigs.yaml)
   has the configs with the names this chart defaults to
   (`acr-promoter-source`, `acr-promoter-destination`). Each authenticates
   with the provider pod's projected service account token (`OIDCTokenFile`),
   so the provider identities need federated credentials too, but no secret:

   | Tenant | ProviderConfigs | The identity needs |
   |---|---|---|
   | Source | `azuread.m.upbound.io` and `azure.m.upbound.io` ClusterProviderConfigs, both named by `source.providerConfigRef` | An app registration in the source tenant with federated credentials for the `provider-azuread` and `provider-azure-authorization` service accounts; the Microsoft Graph application permission `Application.ReadWrite.OwnedBy` (admin consented), which lets it create and manage only the app registrations it owns; `Role Based Access Control Administrator` on the source registry, ideally with a condition that allows assigning only `AcrPull`. |
   | Destination | `azure.m.upbound.io` ClusterProviderConfig named by `destination.providerConfigRef.azure` | An identity in the destination tenant (a user-assigned managed identity works) with federated credentials for the `provider-azure-managedidentity` and `provider-azure-authorization` service accounts; `Managed Identity Contributor` on `destination.resourceGroupName`; `Role Based Access Control Administrator` on the destination registry, ideally limited to assigning `AcrPush`. |

   A ProviderConfig with `credentials.source: Secret` and a service principal
   secret works too, at the cost of a stored secret. Unlike `terraform apply`
   run by a person, these provider identities are standing credentials in the
   cluster: scope them as tightly as the table shows.
4. **The cluster that runs acr-promoter** has its OIDC issuer and workload
   identity enabled
   (`az aks update -g <rg> -n <cluster> --enable-oidc-issuer --enable-workload-identity`).
   Its issuer URL is `oidcIssuerUrl`.

The destination resource group and both registries must already exist; the
chart takes their names and resource IDs, as the Terraform example does.

## Install

```sh
helm install acr-promoter-identity ./charts/acr-promoter-identity-crossplane \
  --namespace crossplane-system \
  --set oidcIssuerUrl="$(az aks show -g <rg> -n <cluster> --query oidcIssuerProfile.issuerUrl -o tsv)" \
  --set source.registryId="$(az acr show -n exampledev --query id -o tsv)" \
  --set destination.registryId="$(az acr show -n exampleprod --query id -o tsv)" \
  --set destination.resourceGroupName=rg-acr-promoter \
  --set destination.location=westeurope
```

Namespaced managed resources are created in the release namespace; a
`ProviderConfig` (rather than a `ClusterProviderConfig`) must be in that
namespace too. For one side only, add `--set destination.enabled=false` or
`--set source.enabled=false` and leave the other side's values out.

`serviceAccount.namespace` and `serviceAccount.name` (both `acr-promoter` by
default) must match the acr-promoter release: its namespace and its service
account, which is the release's full name unless `serviceAccount.name` is set
in that chart.

### Role assignments come second

Terraform passes the new service principal's and managed identity's object
IDs straight into the role assignments. Crossplane cannot: a `RoleAssignment`
has no reference to a principal ID, and the source service principal is
managed by a different provider. So the chart renders a role assignment only
once its principal ID is known, and the first install's notes say which are
pending. When the identities are `Ready`:

```sh
kubectl get managed -n crossplane-system -l app.kubernetes.io/instance=acr-promoter-identity
helm upgrade acr-promoter-identity ./charts/acr-promoter-identity-crossplane -n crossplane-system --reuse-values
```

The upgrade reads the IDs from the live resources with Helm's `lookup`.
`lookup` sees nothing under `helm template` and in GitOps tools such as Argo
CD, so there set `source.servicePrincipalObjectId` and
`destination.principalId` instead (the notes print the commands that read
them). Set `lookupPrincipalIds: false` to rely on the values alone.

## Values for the acr-promoter chart

These map onto the [acr-promoter chart](../acr-promoter) the way the
Terraform example's `helm_values` output does:

| acr-promoter value | Terraform output | Read from |
|---|---|---|
| `workloadIdentity.clientId` | `module.destination.client_id` | `UserAssignedIdentity` `<release>-destination-identity`, `status.atProvider.clientId` |
| `config.source.clientId` | `module.source.client_id` | `Application` `<release>-source-application`, `status.atProvider.clientId` |
| `config.source.tenantId` | `module.source.tenant_id` | `Principal` `<release>-source-service-principal`, `status.atProvider.applicationTenantId` |
| `config.source.registry`, `config.destination.registry` | the registries' `login_server` | The registries' login servers, e.g. `exampledev.azurecr.io` |

For a release named `acr-promoter-identity` in `crossplane-system` with both
sides enabled:

```sh
get() { kubectl get "$1" "acr-promoter-identity-$2" -n crossplane-system -o jsonpath="{.status.atProvider.$3}"; }
cat > promoter-values.yaml <<EOF
workloadIdentity:
  clientId: $(get userassignedidentities.managedidentity.azure.m.upbound.io destination-identity clientId)
config:
  source:
    registry: exampledev.azurecr.io
    tenantId: $(get principals.serviceprincipals.azuread.m.upbound.io source-service-principal applicationTenantId)
    clientId: $(get applications.applications.azuread.m.upbound.io source-application clientId)
  destination:
    registry: exampleprod.azurecr.io
EOF
helm install acr-promoter ./charts/acr-promoter -n acr-promoter --create-namespace -f promoter-values.yaml
```

When each organization installs its own half, the source tenant's admins
hand `config.source.clientId` and `config.source.tenantId` to the team that
runs acr-promoter. With `apiScope: cluster`, drop `.m` from the resource
types and `-n crossplane-system`.

## Values

`values.yaml` documents every value.

| Value | Default | Purpose |
|---|---|---|
| `oidcIssuerUrl` | | OIDC issuer of the cluster that runs acr-promoter (required) |
| `serviceAccount.namespace`, `.name` | `acr-promoter` | The acr-promoter service account both credentials trust |
| `audience` | `api://AzureADTokenExchange` | Token audience |
| `apiScope` | `namespaced` | `namespaced` (`*.m.upbound.io`, Crossplane v2) or `cluster` (legacy `*.upbound.io`) |
| `source.enabled`, `destination.enabled` | `true` | Which sides to create |
| `source.providerConfigRef.azuread`, `.azure`, `.kind` | `acr-promoter-source`, `ClusterProviderConfig` | ProviderConfigs for the source tenant |
| `source.registryId` | | Resource ID of the source registry (required for the source side) |
| `source.roleDefinitionName`, `.additionalRoleDefinitionNames` | `AcrPull`, `[]` | Roles on the source registry; for ABAC registries `Container Registry Repository Reader` plus `Container Registry Repository Catalog Lister` |
| `source.displayName`, `.owners`, `.notes` | | The app registration |
| `source.servicePrincipalObjectId` | | Skips the lookup for the source role assignments |
| `destination.providerConfigRef.azure`, `.kind` | `acr-promoter-destination`, `ClusterProviderConfig` | ProviderConfig for the destination tenant |
| `destination.name`, `.resourceGroupName`, `.location`, `.tags` | `id-acr-promoter` | The managed identity (resource group and location required) |
| `destination.registryId` | | Resource ID of the destination registry (required for the destination side) |
| `destination.roleDefinitionName` | `AcrPush` | Role on the destination registry; `Container Registry Repository Writer` for ABAC registries |
| `destination.principalId` | | Skips the lookup for the destination role assignment |
| `source.federatedCredentialName`, `destination.federatedCredentialName` | `<namespace>-<service account>` | Federated credential names |
| `lookupPrincipalIds` | `true` | Read principal IDs from the live resources on install and upgrade |
| `managementPolicies` | | Crossplane management policies, e.g. without `Delete` to keep the Azure resources when the release is uninstalled |
| `commonLabels`, `commonAnnotations` | | Added to every managed resource |

## Differences from the Terraform modules

- **Owners.** The Terraform source module makes the identity running
  Terraform the app registration's owner when `owners` is empty. Crossplane
  cannot look that identity up, so `source.owners` is used as given. With
  `Application.ReadWrite.OwnedBy` the provider's identity owns what it
  creates.
- **Role assignments wait for principal IDs**, as described above.
- **No lookups of Azure data.** The Terraform example reads the cluster's
  issuer, its location and the registries' IDs and login servers through
  data sources; here they are values.
- **Uninstalling deletes the Azure resources**, as `terraform destroy` would,
  unless `managementPolicies` leaves out `Delete`.

## Validation

`make helm-lint` and `make helm-test` lint the chart and check its rendered
manifests: the resources each side creates, the references between them,
issuers, subjects and audiences, role assignments, both API scopes and the
error for each missing value. `make crossplane-kind` installs the CRDs of the
pinned Crossplane and provider releases into a throwaway kind cluster,
submits every rendered manifest and the examples with a server-side dry run,
so the API server checks them against the CRDs' schemas and validation
rules, and checks the two-step role assignment flow. CI runs all three. None
of it reaches Azure: the chart has not been exercised against real tenants
by these checks.

A Crossplane composite resource (an XRD and a Composition) could wire the
principal IDs into the role assignments without the second step and offer a
single `AcrPromoterIdentity` API; that is a possible follow-up.
