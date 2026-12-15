{{/*
The bridge's port. Fixed: the container, the probes, the config's metrics
listen address, the Service and the NetworkPolicy all use it.
*/}}
{{- define "statefs-slack.port" -}}8080{{- end -}}

{{- define "statefs-slack.labels" -}}
app.kubernetes.io/name: statefs-slack
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{/* The bridge's pods, apart from the enroll Job's pod. */}}
{{- define "statefs-slack.selectorLabels" -}}
app.kubernetes.io/name: statefs-slack
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: bridge
{{- end -}}

{{- define "statefs-slack.image" -}}
{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end -}}
