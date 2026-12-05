{{- define "compy.name" -}}
{{- printf "%s-compy" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- define "compy.selector" -}}
app.kubernetes.io/name: compy
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end -}}
