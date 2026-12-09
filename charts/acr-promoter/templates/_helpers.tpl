{{/* Chart name. */}}
{{- define "acr-promoter.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Fully qualified release name. CronJob names are limited to 52 characters. */}}
{{- define "acr-promoter.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 52 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 52 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 52 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "acr-promoter.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "acr-promoter.selectorLabels" -}}
app.kubernetes.io/name: {{ include "acr-promoter.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "acr-promoter.labels" -}}
helm.sh/chart: {{ include "acr-promoter.chart" . }}
{{ include "acr-promoter.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "acr-promoter.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "acr-promoter.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "acr-promoter.image" -}}
{{- if .Values.image.digest }}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest }}
{{- else }}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) }}
{{- end }}
{{- end }}

{{/*
The promoter configuration: .Values.config, with the gate's key and trusted
root pointed at the files this chart mounts.
*/}}
{{- define "acr-promoter.config" -}}
{{- $cfg := deepCopy .Values.config }}
{{- $gate := default dict $cfg.gate }}
{{- if .Values.gate.publicKey }}
{{- $_ := set $gate "key" "/etc/acr-promoter/gate/cosign.pub" }}
{{- end }}
{{- if .Values.gate.trustedRoot }}
{{- $_ := set $gate "trustedRoot" "/etc/acr-promoter/gate/trusted_root.json" }}
{{- end }}
{{- $_ := set $cfg "gate" $gate }}
{{- toYaml $cfg }}
{{- end }}

{{/* Fail early with a clear message when required values are missing. */}}
{{- define "acr-promoter.validate" -}}
{{- $src := .Values.config.source }}
{{- $dst := .Values.config.destination }}
{{- if not $src.registry }}
{{- fail "config.source.registry is required (e.g. example-dev.azurecr.io)" }}
{{- end }}
{{- if not $dst.registry }}
{{- fail "config.destination.registry is required (e.g. example-prod.azurecr.io)" }}
{{- end }}
{{- if and (eq (toString $src.auth) "federated-app") (or (not $src.tenantId) (not $src.clientId)) }}
{{- fail "config.source.tenantId and config.source.clientId are required for federated-app auth" }}
{{- end }}
{{- if and (eq (toString $dst.auth) "workload-identity") .Values.workloadIdentity.enabled (not .Values.workloadIdentity.clientId) (not $dst.clientId) }}
{{- fail "workloadIdentity.clientId is required: the client ID of the managed identity with AcrPush on the destination registry" }}
{{- end }}
{{- if and .Values.config.gate.enabled (not .Values.gate.publicKey) (not .Values.config.gate.key) (not .Values.config.gate.issuer) (not .Values.config.gate.issuerRegexp) }}
{{- fail "config.gate.enabled requires gate.publicKey (key-based) or config.gate.issuer and config.gate.identity (keyless)" }}
{{- end }}
{{- end }}
