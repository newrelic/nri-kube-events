{{/* vim: set filetype=mustache: */}}

{{- define "nri-kube-events.securityContext.pod" -}}
{{- $defaults := fromYaml ( include "nriKubernetes.securityContext.podDefaults" . ) -}}
{{- $compatibilityLayer := include "nri-kube-events.compatibility.securityContext.pod" . | fromYaml -}}
{{- $commonLibrary := fromYaml ( include "newrelic.common.securityContext.pod" . ) -}}

{{- $finalSecurityContext := dict -}}
{{- if $commonLibrary -}}
    {{- $finalSecurityContext = mustMergeOverwrite $commonLibrary $compatibilityLayer  -}}
{{- else -}}
    {{- $finalSecurityContext = mustMergeOverwrite $defaults $compatibilityLayer  -}}
{{- end -}}
{{- toYaml $finalSecurityContext -}}
{{- end -}}



{{- /* These are the defaults that are used for all the containers in this chart */ -}}
{{- define "nriKubernetes.securityContext.podDefaults" -}}
runAsUser: 1000
runAsNonRoot: true
fsGroup: 1000
{{- end -}}



{{- define "nri-kube-events.securityContext.container" -}}
{{- if include "newrelic.common.securityContext.container" . -}}
{{- include "newrelic.common.securityContext.container" . -}}
{{- else -}}
privileged: false
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
{{- end -}}
{{- end -}}



{{- /*  */ -}}
{{- define "nri-kube-events.agentConfig" -}}
is_forward_only: true
http_server_enabled: true
http_server_port: 8001
{{ include "newrelic.common.agentConfig.defaults" . }}
{{- end -}}
{{- /* Returns the automountServiceAccountToken line for ServiceAccounts and pods, only if the user set the value. */ -}}
{{- define "nri-kube-events.automountServiceAccountToken" -}}
{{- if kindIs "bool" .Values.automountServiceAccountToken -}}
automountServiceAccountToken: {{ .Values.automountServiceAccountToken }}
{{- end -}}
{{- end -}}

{{- /* Returns "true" if the projected ServiceAccount token is enabled. It replaces the token the kubelet no longer mounts. */ -}}
{{- define "nri-kube-events.projectedToken.enabled" -}}
{{- if .Values.projectedServiceAccountToken.enabled -}}
  {{- if not (and (kindIs "bool" .Values.automountServiceAccountToken) (not .Values.automountServiceAccountToken)) -}}
    {{- fail "projectedServiceAccountToken.enabled requires automountServiceAccountToken: false, otherwise the default token is already mounted at the same path" -}}
  {{- end -}}
  true
{{- end -}}
{{- end -}}

{{- define "nri-kube-events.projectedToken.volumeName" -}}
nr-kube-api-access
{{- end -}}

{{- /*
Projected volume with the token, the cluster CA and the namespace: the same three files the kubelet mounts by default.
The token is short lived and rotated by the kubelet.
*/ -}}
{{- define "nri-kube-events.projectedToken.volume" -}}
- name: {{ include "nri-kube-events.projectedToken.volumeName" . }}
  projected:
    defaultMode: 0444
    sources:
      - serviceAccountToken:
          path: token
          expirationSeconds: {{ .Values.projectedServiceAccountToken.expirationSeconds }}
          {{- with .Values.projectedServiceAccountToken.audience }}
          audience: {{ . | quote }}
          {{- end }}
      - configMap:
          name: kube-root-ca.crt
          items:
            - key: ca.crt
              path: ca.crt
      - downwardAPI:
          items:
            - path: namespace
              fieldRef:
                apiVersion: v1
                fieldPath: metadata.namespace
{{- end -}}

{{- define "nri-kube-events.projectedToken.volumeMount" -}}
- name: {{ include "nri-kube-events.projectedToken.volumeName" . }}
  mountPath: /var/run/secrets/kubernetes.io/serviceaccount
  readOnly: true
{{- end -}}
