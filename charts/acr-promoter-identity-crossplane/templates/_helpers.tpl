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

{{/*
apiVersion of a Crossplane v2 namespaced managed resource. Arg: the API
group's prefix, e.g. "managedidentity.azure".
*/}}
{{- define "identity.apiVersion" -}}
{{- printf "%s.m.upbound.io/v1beta1" . }}
{{- end }}

{{/* Names of the managed resources, shared by the templates and NOTES.txt. */}}
{{- define "identity.resourceName" -}}
{{- printf "%s-%s" (include "identity.fullname" (index . 0)) (index . 1) }}
{{- end }}

{{/* Metadata for a managed resource. Args: dict ctx name component [annotations]. */}}
{{- define "identity.metadata" -}}
{{- $ctx := .ctx -}}
name: {{ .name }}
namespace: {{ $ctx.Release.Namespace }}
labels:
  helm.sh/chart: {{ include "identity.chart" $ctx }}
  app.kubernetes.io/name: {{ include "identity.name" $ctx }}
  app.kubernetes.io/instance: {{ $ctx.Release.Name }}
  app.kubernetes.io/managed-by: {{ $ctx.Release.Service }}
  app.kubernetes.io/part-of: acr-promoter
  app.kubernetes.io/component: {{ .component }}
{{- with .annotations }}
annotations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end }}

{{/* providerConfigRef for a managed resource's spec. Args: dict name kind. */}}
{{- define "identity.specCommon" -}}
providerConfigRef:
  kind: {{ .kind }}
  name: {{ .name }}
{{- end }}

{{- define "identity.subject" -}}
{{- printf "system:serviceaccount:%s:%s" .Values.serviceAccount.namespace .Values.serviceAccount.name }}
{{- end }}

{{/* Name of both federated credentials, as in the Terraform modules. */}}
{{- define "identity.credentialName" -}}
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
{{- $obj := lookup (include "identity.apiVersion" .group) .kind $ctx.Release.Namespace .name }}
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
{{- range $side := list "source" "destination" }}
{{- $s := index $v $side }}
{{- if and $s.enabled (not (has (toString $s.providerConfigRef.kind) (list "ClusterProviderConfig" "ProviderConfig"))) }}
{{- fail (printf "%s.providerConfigRef.kind must be ClusterProviderConfig or ProviderConfig" $side) }}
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
