#!/usr/bin/env bash
# Checks charts/acr-promoter-identity-crossplane and examples/crossplane
# against the real Crossplane and provider CRDs.
#
# It creates a throwaway kind cluster (its kubeconfig never touches yours),
# installs the CRDs of the pinned provider and Crossplane releases, renders
# the chart for every values file in its ci/ directory in both API scopes,
# and submits everything with `kubectl apply --dry-run=server`. The API
# server checks each manifest against the CRD's OpenAPI schema and CEL rules
# (such as "spec.forProvider.principalId is a required parameter") without
# storing anything. It then installs the chart for real, plays the provider
# by writing the identities' principal IDs into their status, and checks that
# `helm upgrade` adds the role assignments. No Crossplane, provider or Azure
# account is involved.
#
# Requires docker, kind, kubectl, helm and curl. To use an existing
# disposable cluster instead, set SCHEMA_KUBECONFIG to its kubeconfig; the
# CRDs and a test release are installed there and left behind.
set -euo pipefail

AZURE_VERSION="${PROVIDER_AZURE_VERSION:-v2.8.0}"
AZUREAD_VERSION="${PROVIDER_AZUREAD_VERSION:-v2.5.0}"
CROSSPLANE_VERSION="${CROSSPLANE_VERSION:-v2.5.0}"
CLUSTER="${SCHEMA_CLUSTER:-acr-promoter-crossplane-schema}"

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
chart="$root/charts/acr-promoter-identity-crossplane"
work="$(mktemp -d)"
created_cluster=""

cleanup() {
	if [[ -n "$created_cluster" ]]; then
		kind delete cluster --name "$CLUSTER" --kubeconfig "$work/kubeconfig" >/dev/null 2>&1 || true
	fi
	rm -rf "$work"
}
trap cleanup EXIT

if [[ -n "${SCHEMA_KUBECONFIG:-}" ]]; then
	export KUBECONFIG="$SCHEMA_KUBECONFIG"
else
	export KUBECONFIG="$work/kubeconfig"
	echo "Creating kind cluster $CLUSTER"
	kind create cluster -q --name "$CLUSTER" --kubeconfig "$KUBECONFIG" --wait 120s >/dev/null
	created_cluster=1
fi

crds=(
	"crossplane-contrib/provider-upjet-azure/$AZURE_VERSION/package/crds/azure.m.upbound.io_clusterproviderconfigs.yaml"
	"crossplane-contrib/provider-upjet-azure/$AZURE_VERSION/package/crds/azure.m.upbound.io_providerconfigs.yaml"
	"crossplane-contrib/provider-upjet-azure/$AZURE_VERSION/package/crds/azure.upbound.io_providerconfigs.yaml"
	"crossplane-contrib/provider-upjet-azuread/$AZUREAD_VERSION/package/crds/azuread.m.upbound.io_clusterproviderconfigs.yaml"
	"crossplane-contrib/provider-upjet-azuread/$AZUREAD_VERSION/package/crds/azuread.m.upbound.io_providerconfigs.yaml"
	"crossplane-contrib/provider-upjet-azuread/$AZUREAD_VERSION/package/crds/azuread.upbound.io_providerconfigs.yaml"
	"crossplane/crossplane/$CROSSPLANE_VERSION/cluster/crds/pkg.crossplane.io_providers.yaml"
	"crossplane/crossplane/$CROSSPLANE_VERSION/cluster/crds/pkg.crossplane.io_deploymentruntimeconfigs.yaml"
)
for scope in "" ".m"; do
	crds+=(
		"crossplane-contrib/provider-upjet-azure/$AZURE_VERSION/package/crds/managedidentity.azure$scope.upbound.io_userassignedidentities.yaml"
		"crossplane-contrib/provider-upjet-azure/$AZURE_VERSION/package/crds/managedidentity.azure$scope.upbound.io_federatedidentitycredentials.yaml"
		"crossplane-contrib/provider-upjet-azure/$AZURE_VERSION/package/crds/authorization.azure$scope.upbound.io_roleassignments.yaml"
		"crossplane-contrib/provider-upjet-azuread/$AZUREAD_VERSION/package/crds/applications.azuread$scope.upbound.io_applications.yaml"
		"crossplane-contrib/provider-upjet-azuread/$AZUREAD_VERSION/package/crds/applications.azuread$scope.upbound.io_federatedidentitycredentials.yaml"
		"crossplane-contrib/provider-upjet-azuread/$AZUREAD_VERSION/package/crds/serviceprincipals.azuread$scope.upbound.io_principals.yaml"
	)
done

mkdir -p "$work/crds"
echo "Fetching CRDs: provider-family-azure $AZURE_VERSION, provider-azuread $AZUREAD_VERSION, Crossplane $CROSSPLANE_VERSION"
for crd in "${crds[@]}"; do
	curl -fsSL --retry 3 -o "$work/crds/$(basename "$crd")" "https://raw.githubusercontent.com/$crd"
done
# Server-side apply: the larger CRDs exceed the client-side annotation limit.
kubectl apply --server-side -f "$work/crds" >/dev/null
kubectl wait --for=condition=Established --timeout=60s -f "$work/crds" >/dev/null

ns=acr-promoter-identity
kubectl create namespace "$ns" --dry-run=client -o yaml | kubectl apply -f - >/dev/null

failed=0
check() {
	local label="$1" file="$2"
	if out="$(kubectl apply --warnings-as-errors --dry-run=server -f "$file" 2>&1)"; then
		printf 'ok    %s (%s objects)\n' "$label" "$(grep -c . <<<"$out")"
	else
		printf 'FAIL  %s\n%s\n' "$label" "$out"
		failed=1
	fi
}

for values in "$chart"/ci/*.yaml; do
	for scope in namespaced cluster; do
		out="$work/$(basename "$values" .yaml)-$scope.yaml"
		helm template schema "$chart" -n "$ns" -f "$values" --set apiScope="$scope" >"$out"
		check "chart $(basename "$values") apiScope=$scope" "$out"
	done
done
for example in "$root"/examples/crossplane/*.yaml; do
	check "examples/crossplane/$(basename "$example")" "$example"
done

# The two-phase install: role assignments appear once lookup finds the
# principal IDs the providers write into status.atProvider.
release=lookup
helm upgrade --install "$release" "$chart" -n "$ns" -f "$chart/ci/test-values.yaml" \
	--set source.servicePrincipalObjectId= --set destination.principalId= >/dev/null
role_assignments() {
	kubectl get roleassignments.authorization.azure.m.upbound.io -n "$ns" \
		-l app.kubernetes.io/instance="$release" \
		-o jsonpath='{range .items[*]}{.spec.forProvider.principalId}{"\n"}{end}' | sort | uniq -c | awk '{print $2 "x" $1}' | paste -sd' ' -
}
before="$(role_assignments)"
kubectl patch userassignedidentities.managedidentity.azure.m.upbound.io "$release-destination-identity" -n "$ns" \
	--subresource=status --type=merge -p '{"status":{"atProvider":{"principalId":"77777777-7777-7777-7777-777777777777"}}}' >/dev/null
kubectl patch principals.serviceprincipals.azuread.m.upbound.io "$release-source-service-principal" -n "$ns" \
	--subresource=status --type=merge -p '{"status":{"atProvider":{"objectId":"88888888-8888-8888-8888-888888888888"}}}' >/dev/null
helm upgrade "$release" "$chart" -n "$ns" --reuse-values >/dev/null
after="$(role_assignments)"
want="77777777-7777-7777-7777-777777777777x1 88888888-8888-8888-8888-888888888888x2"
if [[ -z "$before" && "$after" == "$want" ]]; then
	echo "ok    role assignments follow the principal IDs on helm upgrade"
else
	printf 'FAIL  role assignments: before upgrade %q, after %q, want %q\n' "$before" "$after" "$want"
	failed=1
fi
helm uninstall "$release" -n "$ns" >/dev/null

exit "$failed"
