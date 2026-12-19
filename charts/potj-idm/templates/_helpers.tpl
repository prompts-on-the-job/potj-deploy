{{- define "potj-idm.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 40 | trimSuffix "-" }}
{{- else }}
{{- .Release.Name | trunc 40 | trimSuffix "-" }}
{{- end }}
{{- end }}

{{- define "potj-idm.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | quote }}
app.kubernetes.io/name: {{ default .Chart.Name .Values.nameOverride | quote }}
app.kubernetes.io/instance: {{ .Release.Name | quote }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service | quote }}
app.kubernetes.io/part-of: prompts-on-the-job
{{- end }}

{{/* ":8443" when externalPort is set and not 443, else "". */}}
{{- define "potj-idm.portSuffix" -}}
{{- if and .Values.externalPort (ne (int .Values.externalPort) 443) }}:{{ .Values.externalPort }}{{ end }}
{{- end }}

{{- define "potj-idm.authHost" -}}
{{- printf "%s.%s" .Values.hosts.auth .Values.domain }}
{{- end }}

{{- define "potj-idm.authUrl" -}}
{{- printf "https://%s%s" (include "potj-idm.authHost" .) (include "potj-idm.portSuffix" .) }}
{{- end }}

{{- define "potj-idm.wwwUrl" -}}
{{- printf "https://%s.%s%s" .Values.hosts.www .Values.domain (include "potj-idm.portSuffix" .) }}
{{- end }}

{{- define "potj-idm.dbClusterName" -}}
{{- printf "%s-db" (include "potj-idm.fullname" .) }}
{{- end }}

{{- define "potj-idm.bootstrapAdminSecret" -}}
{{- .Values.keycloak.bootstrapAdmin.existingSecret | default (printf "%s-bootstrap-admin" (include "potj-idm.fullname" .)) }}
{{- end }}

{{- define "potj-idm.bootstrapServiceSecret" -}}
{{- .Values.keycloak.bootstrapAdmin.serviceExistingSecret | default (printf "%s-bootstrap-service" (include "potj-idm.fullname" .)) }}
{{- end }}

{{/*
Value of a key in an existing Secret, else a new random one. Keeps generated
secrets stable across upgrades. Args: ctx, name, key, length.
*/}}
{{- define "potj-idm.keepOrGenerate" -}}
{{- $existing := lookup "v1" "Secret" .ctx.Release.Namespace .name }}
{{- if and $existing (hasKey ($existing.data | default dict) .key) }}
{{- index $existing.data .key | b64dec }}
{{- else }}
{{- randAlphaNum (int .length) }}
{{- end }}
{{- end }}

{{/* Env var name for a municipality's IdP client secret. */}}
{{- define "potj-idm.idpSecretEnv" -}}
{{- printf "IDP_SECRET_%s" (. | upper | replace "-" "_") }}
{{- end }}

{{/* Base URL of the Django app's static files, used by the login theme. */}}
{{- define "potj-idm.loginThemeAssetsUrl" -}}
{{- .Values.keycloak.loginTheme.assetsUrl | default (printf "%s/assets" (include "potj-idm.wwwUrl" .)) | trimSuffix "/" }}
{{- end }}

{{/*
Login theme files as ConfigMap keys: files/theme/login/template.ftl becomes
key "login__template.ftl" (keys cannot contain "/"); the Keycloak pod mounts
each key back at its path.
*/}}
{{- define "potj-idm.loginThemeKey" -}}
{{- trimPrefix "files/theme/" . | replace "/" "__" }}
{{- end }}

{{/*
Whether the login theme has this file ("path", with "root" for the values).
The page that refuses a first sign-in replaces Keycloak's profile form, so it
is only there with realm.idpOnly.
*/}}
{{- define "potj-idm.loginThemeHas" -}}
{{- or .root.Values.realm.idpOnly (ne (base .path) "idp-review-user-profile.ftl") -}}
{{- end -}}
