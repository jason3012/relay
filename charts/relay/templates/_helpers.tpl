{{- define "relay.labels" -}}
app.kubernetes.io/part-of: relay
app.kubernetes.io/component: {{ . }}
{{- end }}

{{- define "relay.env" -}}
- name: RELAY_DATABASE_URL
  valueFrom: {secretKeyRef: {name: {{ .Values.databaseSecret }}, key: url}}
- name: RELAY_METRICS_ADDR
  value: ":9090"
- name: RELAY_CLOCK_SPEED
  value: {{ .Values.clockSpeed | quote }}
- name: RELAY_ALLOW_PRIVATE_ADDRESSES
  value: {{ .Values.allowPrivateAddresses | quote }}
- name: RELAY_ENDPOINT_LIMIT
  value: {{ .Values.endpointLimit | quote }}
- name: RELAY_QUEUE_NAME
  value: {{ .Values.queue.name }}
- name: AWS_REGION
  value: {{ .Values.aws.region }}
{{- with .Values.aws.sqsEndpoint }}
- name: AWS_ENDPOINT_URL_SQS
  value: {{ . }}
{{- end }}
- name: AWS_ACCESS_KEY_ID
  valueFrom: {secretKeyRef: {name: {{ .Values.aws.secret }}, key: access-key-id}}
- name: AWS_SECRET_ACCESS_KEY
  valueFrom: {secretKeyRef: {name: {{ .Values.aws.secret }}, key: secret-access-key}}
{{- end }}

{{/* What every component's pod shares. */}}
{{- define "relay.pod" -}}
securityContext:
  runAsNonRoot: true
  seccompProfile: {type: RuntimeDefault}
automountServiceAccountToken: false
initContainers:
  # Every pod may try. A database lock lets one do the work.
  - name: migrate
    image: {{ .Values.image }}
    args: [migrate]
    env: {{- include "relay.env" . | nindent 6 }}
    securityContext: {{- include "relay.security" . | nindent 6 }}
{{- end }}

{{- define "relay.security" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities: {drop: [ALL]}
{{- end }}

{{- define "relay.metrics" -}}
ports:
  - {name: metrics, containerPort: 9090}
livenessProbe:
  httpGet: {path: /healthz, port: metrics}
{{- end }}
