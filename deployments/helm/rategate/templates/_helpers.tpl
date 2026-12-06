{{- define "rategate.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "rategate.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "rategate.selectorLabels" -}}
app.kubernetes.io/name: {{ include "rategate.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "rategate.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{ include "rategate.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "rategate.secretName" -}}
{{- default (include "rategate.fullname" .) .Values.auth.existingSecret }}
{{- end }}

{{- define "rategate.createSecret" -}}
{{- if and (not .Values.auth.existingSecret) (or .Values.auth.apiKey .Values.auth.adminApiKey .Values.auth.redisPassword) }}true{{- end }}
{{- end }}

{{- define "rategate.useSecret" -}}
{{- if or .Values.auth.existingSecret (include "rategate.createSecret" .) }}true{{- end }}
{{- end }}

{{/* The config file, with listener ports forced to match the container. */}}
{{- define "rategate.config" -}}
{{- $cfg := deepCopy .Values.config }}
{{- $server := default (dict) $cfg.server }}
{{- $_ := set $server "rest_host" "0.0.0.0" }}
{{- $_ := set $server "grpc_host" "0.0.0.0" }}
{{- $_ := set $server "rest_port" .Values.ports.rest }}
{{- $_ := set $server "grpc_port" .Values.ports.grpc }}
{{- $_ := set $cfg "server" $server }}
{{- toYaml $cfg }}
{{- end }}
