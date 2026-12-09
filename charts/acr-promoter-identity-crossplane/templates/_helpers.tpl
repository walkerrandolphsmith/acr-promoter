{{/* Chart name. */}}
{{- define "identity.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Prefix for managed resource names: the release name, or fullnameOverride.
Kept short so that "<prefix>-destination-federated-credential" stays readable.
*/}}
{{- define "identity.fullname" -}}
{{- default .Release.Name .Values.fullnameOverride | trunc 40 | trimSuffix "-" }}
{{- end }}

{{- define "identity.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "identity.namespaced" -}}
{{- if eq (toString .Values.apiScope) "namespaced" }}true{{ end }}
{{- end }}

{{/*
apiVersion of a managed resource kind. Args: list $ group kind, e.g.
list $ "managedidentity.azure" "UserAssignedIdentity". The cluster-scoped
azuread Application and Principal moved to v1beta2 in provider-azuread
v2.3.0, which deprecated their v1beta1.
*/}}
{{- define "identity.apiVersion" -}}
{{- $ctx := index . 0 }}
{{- $group := index . 1 }}
{{- $kind := index . 2 }}
{{- if include "identity.namespaced" $ctx }}
{{- printf "%s.m.upbound.io/v1beta1" $group }}
{{- else if has (printf "%s/%s" $group $kind) (list "applications.azuread/Application" "serviceprincipals.azuread/Principal") }}
{{- printf "%s.upbound.io/v1beta2" $group }}
{{- else }}
{{- printf "%s.upbound.io/v1beta1" $group }}
{{- end }}
{{- end }}

{{/* Names of the managed resources, shared by the templates and NOTES.txt. */}}
{{- define "identity.resourceName" -}}
{{- printf "%s-%s" (include "identity.fullname" (index . 0)) (index . 1) }}
{{- end }}

{{/* Metadata for a managed resource. Args: dict ctx name component [annotations]. */}}
{{- define "identity.metadata" -}}
{{- $ctx := .ctx -}}
name: {{ .name }}
{{- if include "identity.namespaced" $ctx }}
namespace: {{ $ctx.Release.Namespace }}
{{- end }}
labels:
  helm.sh/chart: {{ include "identity.chart" $ctx }}
  app.kubernetes.io/name: {{ include "identity.name" $ctx }}
  app.kubernetes.io/instance: {{ $ctx.Release.Name }}
  app.kubernetes.io/managed-by: {{ $ctx.Release.Service }}
  app.kubernetes.io/part-of: acr-promoter
  app.kubernetes.io/component: {{ .component }}
  {{- with $ctx.Values.commonLabels }}
  {{- toYaml . | nindent 2 }}
  {{- end }}
{{- $annotations := merge (deepCopy (default dict .annotations)) (deepCopy (default dict $ctx.Values.commonAnnotations)) }}
{{- with $annotations }}
annotations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end }}

{{/*
providerConfigRef and managementPolicies for a managed resource's spec.
Args: dict ctx name kind. Cluster-scoped resources take only a name.
*/}}
{{- define "identity.specCommon" -}}
{{- $ctx := .ctx -}}
providerConfigRef:
  {{- if include "identity.namespaced" $ctx }}
  kind: {{ .kind }}
  {{- end }}
  name: {{ .name }}
{{- with $ctx.Values.managementPolicies }}
managementPolicies:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end }}

{{- define "identity.subject" -}}
{{- printf "system:serviceaccount:%s:%s" .Values.serviceAccount.namespace .Values.serviceAccount.name }}
{{- end }}

{{- define "identity.defaultCredentialName" -}}
{{- printf "%s-%s" .Values.serviceAccount.namespace .Values.serviceAccount.name }}
{{- end }}

{{/* A role name as a Kubernetes name fragment: "AcrPull" -> "acrpull". */}}
{{- define "identity.roleSlug" -}}
{{- regexReplaceAll "[^a-z0-9]+" (lower .) "-" | trimAll "-" }}
{{- end }}

{{/*
A field of a live managed resource's status.atProvider, or "" when it does
not exist yet, lookup is off, or there is no cluster (helm template).
Args: dict ctx group kind name field.
*/}}
{{- define "identity.lookupAtProvider" -}}
{{- $ctx := .ctx -}}
{{- if $ctx.Values.lookupPrincipalIds }}
{{- $ns := "" }}
{{- if include "identity.namespaced" $ctx }}
{{- $ns = $ctx.Release.Namespace }}
{{- end }}
{{- $obj := lookup (include "identity.apiVersion" (list $ctx .group .kind)) .kind $ns .name }}
{{- dig "status" "atProvider" .field "" $obj }}
{{- end }}
{{- end }}

{{/* Object ID of the source service principal: the value, or the live one. */}}
{{- define "identity.sourcePrincipalId" -}}
{{- if .Values.source.servicePrincipalObjectId }}
{{- .Values.source.servicePrincipalObjectId }}
{{- else }}
{{- include "identity.lookupAtProvider" (dict "ctx" . "group" "serviceprincipals.azuread" "kind" "Principal" "name" (include "identity.resourceName" (list . "source-service-principal")) "field" "objectId") }}
{{- end }}
{{- end }}

{{/* Principal ID of the destination managed identity: the value, or the live one. */}}
{{- define "identity.destinationPrincipalId" -}}
{{- if .Values.destination.principalId }}
{{- .Values.destination.principalId }}
{{- else }}
{{- include "identity.lookupAtProvider" (dict "ctx" . "group" "managedidentity.azure" "kind" "UserAssignedIdentity" "name" (include "identity.resourceName" (list . "destination-identity")) "field" "principalId") }}
{{- end }}
{{- end }}

{{/* Fail early with a clear message when required values are missing. */}}
{{- define "identity.validate" -}}
{{- $v := .Values }}
{{- if not (has (toString $v.apiScope) (list "namespaced" "cluster")) }}
{{- fail (printf "apiScope must be namespaced or cluster, not %q" (toString $v.apiScope)) }}
{{- end }}
{{- if not (or $v.source.enabled $v.destination.enabled) }}
{{- fail "enable source.enabled, destination.enabled or both" }}
{{- end }}
{{- if not $v.oidcIssuerUrl }}
{{- fail "oidcIssuerUrl is required: the OIDC issuer URL of the cluster that runs acr-promoter" }}
{{- end }}
{{- if not (hasPrefix "https://" (toString $v.oidcIssuerUrl)) }}
{{- fail "oidcIssuerUrl must be an https:// URL" }}
{{- end }}
{{- if or (not $v.serviceAccount.namespace) (not $v.serviceAccount.name) }}
{{- fail "serviceAccount.namespace and serviceAccount.name are required: the acr-promoter release's namespace and service account" }}
{{- end }}
{{- if include "identity.namespaced" . }}
{{- range $side := list "source" "destination" }}
{{- $s := index $v $side }}
{{- if and $s.enabled (not (has (toString $s.providerConfigRef.kind) (list "ClusterProviderConfig" "ProviderConfig"))) }}
{{- fail (printf "%s.providerConfigRef.kind must be ClusterProviderConfig or ProviderConfig" $side) }}
{{- end }}
{{- end }}
{{- end }}
{{- if $v.source.enabled }}
{{- if or (not $v.source.providerConfigRef.azuread) (not $v.source.providerConfigRef.azure) }}
{{- fail "source.providerConfigRef.azuread and source.providerConfigRef.azure are required: ProviderConfigs for the source tenant" }}
{{- end }}
{{- if not $v.source.registryId }}
{{- fail "source.registryId is required: the resource ID of the source registry" }}
{{- end }}
{{- if not (regexMatch "(?i)^/subscriptions/[^/]+/resourceGroups/[^/]+/providers/Microsoft.ContainerRegistry/registries/[^/]+$" $v.source.registryId) }}
{{- fail "source.registryId must be a registry resource ID: /subscriptions/<id>/resourceGroups/<rg>/providers/Microsoft.ContainerRegistry/registries/<name>" }}
{{- end }}
{{- if not $v.source.roleDefinitionName }}
{{- fail "source.roleDefinitionName is required, e.g. AcrPull" }}
{{- end }}
{{- end }}
{{- if $v.destination.enabled }}
{{- if not $v.destination.providerConfigRef.azure }}
{{- fail "destination.providerConfigRef.azure is required: the ProviderConfig for the destination tenant" }}
{{- end }}
{{- if not $v.destination.name }}
{{- fail "destination.name is required: the managed identity's name" }}
{{- end }}
{{- if not $v.destination.resourceGroupName }}
{{- fail "destination.resourceGroupName is required: an existing resource group for the managed identity" }}
{{- end }}
{{- if not $v.destination.location }}
{{- fail "destination.location is required: the managed identity's Azure region" }}
{{- end }}
{{- if not $v.destination.registryId }}
{{- fail "destination.registryId is required: the resource ID of the destination registry" }}
{{- end }}
{{- if not (regexMatch "(?i)^/subscriptions/[^/]+/resourceGroups/[^/]+/providers/Microsoft.ContainerRegistry/registries/[^/]+$" $v.destination.registryId) }}
{{- fail "destination.registryId must be a registry resource ID: /subscriptions/<id>/resourceGroups/<rg>/providers/Microsoft.ContainerRegistry/registries/<name>" }}
{{- end }}
{{- if not $v.destination.roleDefinitionName }}
{{- fail "destination.roleDefinitionName is required, e.g. AcrPush" }}
{{- end }}
{{- end }}
{{- end }}
