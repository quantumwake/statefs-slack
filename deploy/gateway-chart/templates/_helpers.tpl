{{- define "gw.port" -}}8080{{- end -}}

{{- define "gw.labels" -}}
app.kubernetes.io/name: statefs-slack-gateway
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "gw.selector" -}}
app.kubernetes.io/name: statefs-slack-gateway
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{- define "gw.image" -}}
{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end -}}

{{/* The name of the Secret that holds the DSN, and its key. */}}
{{- define "gw.dsnSecret" -}}
{{- if eq .Values.postgres.mode "internal" }}{{ .Values.postgres.internal.existingSecret | default (printf "%s-postgres" .Release.Name) }}{{ else }}{{ .Values.postgres.external.existingSecret }}{{ end -}}
{{- end -}}
{{- define "gw.dsnKey" -}}
{{- if eq .Values.postgres.mode "internal" }}dsn{{ else }}{{ .Values.postgres.external.dsnKey }}{{ end -}}
{{- end -}}

{{/* The pod security context of the API and the worker (as v1's). */}}
{{- define "gw.podSecurityContext" -}}
runAsNonRoot: true
runAsUser: 65532
runAsGroup: 65532
fsGroup: 65532
seccompProfile: { type: RuntimeDefault }
{{- end -}}

{{- define "gw.containerSecurityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities: { drop: ["ALL"] }
{{- end -}}

{{/* The environment that the API and the worker share. */}}
{{- define "gw.env" -}}
- name: STATEFS_SLACK_DATABASE_URL
  valueFrom:
    secretKeyRef: { name: {{ include "gw.dsnSecret" . | quote }}, key: {{ include "gw.dsnKey" . | quote }} }
- name: STATEFS_SLACK_SEALING_KEYS
  valueFrom:
    secretKeyRef: { name: {{ .Values.sealing.existingSecret | quote }}, key: {{ .Values.sealing.keysKey | quote }} }
- name: STATEFS_SLACK_SEALING_KEY_ID
  valueFrom:
    secretKeyRef: { name: {{ .Values.sealing.existingSecret | quote }}, key: {{ .Values.sealing.keyIdKey | quote }} }
{{- end -}}

{{/* The environment that only the API reads: the statefs Slack app's two secrets. */}}
{{- define "gw.slackAppEnv" -}}
- name: SLACK_CLIENT_SECRET
  valueFrom:
    secretKeyRef: { name: {{ .Values.slackApp.existingSecret | quote }}, key: {{ .Values.slackApp.clientSecretKey | quote }} }
- name: SLACK_SIGNING_SECRET
  valueFrom:
    secretKeyRef: { name: {{ .Values.slackApp.existingSecret | quote }}, key: {{ .Values.slackApp.signingSecretKey | quote }} }
{{- end -}}
