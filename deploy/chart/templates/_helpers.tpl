{{- define "version" -}}
{{ .Values.version | default .Chart.AppVersion }}
{{- end }}

{{/* Which pods belong to a name: include "selector" (dict "root" $ "name" "api") */}}
{{- define "selector" -}}
app.kubernetes.io/name: {{ .name }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
{{- end }}

{{/* Not for pods: with another version in its labels, a database would start again at every update. */}}
{{- define "labels" -}}
{{ include "selector" . }}
app.kubernetes.io/part-of: cctv-platform
app.kubernetes.io/version: {{ include "version" .root }}
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
{{- end }}

{{- define "platform-image" -}}
{{ .Values.registry }}{{ .Values.images.platform }}:{{ include "version" . }}
{{- end }}

{{/* A variable with a password: include "secret" (list "NATS_PASSWORD" "NATS_API_PASSWORD") */}}
{{- define "secret" -}}
- name: {{ index . 0 }}
  valueFrom: { secretKeyRef: { name: cctv-secrets, key: {{ index . 1 }} } }
{{- end }}

{{/* What every pod has in common: include "pod" 65532. No pod may talk to Kubernetes, and none runs as root. Without
     enableServiceLinks: false, Kubernetes would add variables such as QDRANT_PORT=tcp://10.43.0.7:6334. */}}
{{- define "pod" -}}
automountServiceAccountToken: false
enableServiceLinks: false
securityContext:
  runAsNonRoot: true
  runAsUser: {{ . }}
  runAsGroup: {{ . }}
  fsGroup: {{ . }}
  fsGroupChangePolicy: OnRootMismatch
  seccompProfile: { type: RuntimeDefault }
{{- end }}

{{- define "locked" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities: { drop: [ALL] }
{{- end }}

{{- define "resources" -}}
requests: { cpu: {{ .cpu }}, memory: {{ .memory }} }
limits: { memory: {{ .limit }} }
{{- end }}

{{/* A pod starts again when the file that it reads at its start has changed. */}}
{{- define "checksum" -}}
checksum/config: {{ . | sha256sum }}
{{- end }}

{{- define "nats-client" -}}
- { name: NATS_URL, value: "nats://nats:4222" }
- { name: NATS_USER, value: {{ .user }} }
{{ include "secret" (list "NATS_PASSWORD" .key) }}
{{- end }}

{{/* The password is part of the address, so it has to come first. */}}
{{- define "postgres-client" -}}
{{ include "secret" (list "DATABASE_PASSWORD" .key) }}
- { name: DATABASE_URL, value: "postgres://{{ .role }}:$(DATABASE_PASSWORD)@postgres:5432/cctv" }
{{- end }}

{{- define "clickhouse-client" -}}
- { name: CLICKHOUSE_ADDR, value: "clickhouse:9000" }
- { name: CLICKHOUSE_USER, value: cctv }
{{ include "secret" (list "CLICKHOUSE_PASSWORD" "CLICKHOUSE_PASSWORD") }}
{{- end }}

{{- define "qdrant-client" -}}
- { name: QDRANT_HOST, value: qdrant }
{{ include "secret" (list "QDRANT_API_KEY" "QDRANT_API_KEY") }}
{{- end }}

{{/* What cctvctl needs. With the owner's password it may do everything, so it also gets those of the services, which
     the setup gives to them. */}}
{{- define "administrator" -}}
{{ include "postgres-client" (dict "role" "cctv_owner" "key" "POSTGRES_PASSWORD") }}
{{ include "nats-client" (dict "user" "setup" "key" "NATS_SETUP_PASSWORD") }}
{{ include "clickhouse-client" . }}
{{ include "qdrant-client" . }}
- { name: DETECTIONS_MAX_BYTES, value: {{ .Values.detectionsMaxBytes | int64 | quote }} }
{{- range list "INGEST" "ALERTER" "RECORDER" "API" "CENTRE" "UPLINK" }}
{{ include "secret" (list (printf "%s_DB_PASSWORD" .) (printf "%s_DB_PASSWORD" .)) }}
{{- end }}
{{- end }}

{{/* The check in both probes: include "probes" (dict "tries" 100 "check" "tcpSocket: { port: 9000 }") */}}
{{- define "probes" -}}
startupProbe:
  {{ .check }}
  periodSeconds: 2
  timeoutSeconds: 3
  failureThreshold: {{ .tries }}
readinessProbe:
  {{ .check }}
  periodSeconds: 5
  timeoutSeconds: 5
  failureThreshold: 3
{{- end }}

{{- define "claim" -}}
accessModes: [ReadWriteOnce]
{{- with .root.Values.storage.class }}
storageClassName: {{ . }}
{{- end }}
resources: { requests: { storage: {{ index .root.Values.storage .name }} } }
{{- end }}

{{- define "wait-for-orders" -}}
["sh", "-c", "trap exit TERM; while :; do sleep 3600 & wait $!; done"]
{{- end }}

{{- /* The claim for the backups. Every folder has one of its own, because the place of a volume cannot be changed. */ -}}
{{- define "backups" -}}
backups{{ with .Values.backupFolder }}-{{ sha256sum . | trunc 8 }}{{ end }}
{{- end }}
