{{- define "simple-cd-agent.labels" -}}
app.kubernetes.io/name: simple-cd-agent
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version }}
{{- end -}}
{{- define "simple-cd-agent.selector" -}}
app.kubernetes.io/name: simple-cd-agent
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}
{{/* The target id is the release namespace without its prefix; Vault binds the agent to exactly that namespace. */}}
{{- define "simple-cd-agent.targetID" -}}
{{- if not (hasPrefix "simple-cd-agent-" .Release.Namespace) -}}
{{- fail (printf "install into the namespace simple-cd-agent-<target-id>, not %s" .Release.Namespace) -}}
{{- end -}}
{{- $id := trimPrefix "simple-cd-agent-" .Release.Namespace -}}
{{- if not $id -}}{{- fail "the namespace simple-cd-agent- has no target id" -}}{{- end -}}
{{- $id -}}
{{- end -}}
