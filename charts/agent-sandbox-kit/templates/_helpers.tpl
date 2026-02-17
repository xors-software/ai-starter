{{/*
Expand the name of the chart.
*/}}
{{- define "agent-sandbox-kit.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "agent-sandbox-kit.fullname" -}}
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

{{/*
Common labels.
*/}}
{{- define "agent-sandbox-kit.labels" -}}
helm.sh/chart: {{ include "agent-sandbox-kit.name" . }}
app.kubernetes.io/part-of: agent-sandbox-kit
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Image reference helper.
*/}}
{{- define "agent-sandbox-kit.image" -}}
{{ .Values.global.imageRegistry }}/{{ .repository }}:{{ .tag }}
{{- end }}
