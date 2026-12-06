{{/* Release name alone when it already contains the chart name (release "frankie" -> "frankie"). */}}
{{- define "frankie.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "frankie.labels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- /* "+" is not allowed in a label value; Flux versions charts built from git as 0.1.0+<revision>. */}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end -}}

{{/* Labels selecting one platform component, e.g. include "frankie.componentLabels" (list . "egress-proxy") */}}
{{- define "frankie.componentLabels" -}}
{{- $root := index . 0 -}}
app.kubernetes.io/instance: {{ $root.Release.Name }}
app.kubernetes.io/component: {{ index . 1 }}
{{- end -}}

{{- define "frankie.image" -}}
{{- $root := index . 0 -}}
{{- $override := index $root.Values.images.overrides (index . 1) -}}
{{- if $override -}}
{{ $override }}
{{- else -}}
{{ $root.Values.images.registry }}/frankie-{{ index . 1 }}:{{ include "frankie.imageTag" $root }}
{{- end -}}
{{- end -}}

{{/* The platform images' tag: images.tag, or else sha-<commit> taken from the
     chart version Flux gives a chart it packages from Git (0.1.0+<12-char
     commit>.<n>). Taking it from the chart keeps chart and images on one
     commit: a values change that names a new tag can otherwise start an
     upgrade before Flux has packaged the matching chart. */}}
{{- define "frankie.imageTag" -}}
{{- if .Values.images.tag -}}
{{ .Values.images.tag }}
{{- else -}}
{{- $commit := regexFind "^[0-9a-f]{12}" (regexReplaceAll "^[^+]*\\+?" .Chart.Version "") -}}
{{- if not $commit -}}
{{- fail "images.tag is required, e.g. --set images.tag=sha-<commit>, unless Flux packages the chart from Git" -}}
{{- end -}}
sha-{{ trunc 7 $commit }}
{{- end -}}
{{- end -}}

{{/* The control plane's non-secret configuration (internal/controlplane/config.go). */}}
{{- define "frankie.controlplaneConfig" -}}
{{- $full := include "frankie.fullname" . -}}
{{- $a := .Values.controlPlane.agent -}}
{{- $coder := .Values.podResources.coder.limits -}}
{{- $repos := list -}}
{{- range .Values.controlPlane.repos -}}
{{- $repos = append $repos (dict "name" (required "controlPlane.repos[].name is required" .name) "upstream" (required "controlPlane.repos[].upstream is required" .upstream) "keyPrefix" (required "controlPlane.repos[].keyPrefix is required" .keyPrefix) "baseBranch" (default "main" .baseBranch)) -}}
{{- end -}}
{{- /* llmGateway.providers seed the model providers once (D166): the control plane
       inserts them, with the key from each provider's Secret when it exists,
       and the web UI owns them afterwards. Model ids are unique across providers. */ -}}
{{- $providers := list -}}
{{- $served := dict -}}
{{- range $p := .Values.llmGateway.providers -}}
{{- $models := list -}}
{{- range $m := $p.models -}}
{{- $id := $m -}}
{{- $entry := dict -}}
{{- if kindIs "map" $m -}}
{{- $id = required "llmGateway.providers[].models[].id is required" $m.id -}}
{{- $_ := set $entry "inputUSDPerMTok" (required "llmGateway.providers[].models[].inputUSDPerMTok is required" $m.inputUSDPerMTok) -}}
{{- $_ := set $entry "outputUSDPerMTok" (required "llmGateway.providers[].models[].outputUSDPerMTok is required" $m.outputUSDPerMTok) -}}
{{- end -}}
{{- if hasKey $served $id -}}
{{- fail (printf "llmGateway.providers: model %q is served by both %s and %s; model ids must be unique" $id (get $served $id) $p.name) -}}
{{- end -}}
{{- $_ := set $served $id $p.name -}}
{{- $_ := set $entry "id" $id -}}
{{- $models = append $models $entry -}}
{{- end -}}
{{- $providers = append $providers (dict "name" $p.name "kind" $p.name "apiBase" (toString (default "" $p.apiBase)) "rpm" $p.rpm "tpm" $p.tpm "keyEnv" (include "frankie.providerSeedKeyEnv" $p.name) "models" $models) -}}
{{- end -}}
{{- $tc := .Values.toolchains -}}
{{- $gate := .Values.controlPlane.gate -}}
{{- $gateLimits := .Values.podResources.commandGate.limits -}}
{{- $auth := .Values.controlPlane.auth -}}
{{- if and $auth.previewMode $auth.publicURL -}}
{{- fail "controlPlane.auth.previewMode cannot be enabled with controlPlane.auth.publicURL" -}}
{{- end -}}
{{- if and .Values.webhooks.publicURL (not .Values.webhooks.enabled) -}}
{{- fail "webhooks.publicURL needs webhooks.enabled: the control plane would register webhooks no receiver serves" -}}
{{- end -}}
{{- if and .Values.previews.domain (not $auth.publicURL) -}}
{{- fail "previews.domain needs controlPlane.auth.publicURL: a browser is sent to Frankie to sign in to a preview" -}}
{{- end -}}
{{- if and .Values.previews.ingress.enabled (not .Values.previews.domain) -}}
{{- fail "previews.ingress.enabled needs previews.domain" -}}
{{- end -}}
{{- $cfg := dict
  "objectStore" (include "frankie.objectStoreConfig" . | fromJson)
  "webhooks" (dict "publicURL" (toString (.Values.webhooks.publicURL | default "")))
  "previews" (dict "domain" (toString (.Values.previews.domain | default "")) "listen" (printf ":%v" .Values.previews.proxy.port) "upstreams" (.Values.previews.upstreams | default list))
  "repos" $repos
  "intakeLabel" .Values.controlPlane.intake.label
  "pollInterval" .Values.controlPlane.intake.pollInterval
  "maxConcurrentIssues" (int .Values.scheduler.maxConcurrentIssues)
  "temporal" (dict "address" (printf "%s-temporal:7233" $full) "namespace" .Values.temporal.namespace)
  "gatewayAdminURL" (printf "http://%s-llm-gateway:%v" $full .Values.llmGateway.port)
  "egressProjectAllow" .Values.egressProxy.projectAllow
  "auth" (dict
    "publicURL" (toString ($auth.publicURL | default ""))
    "allowedOrigins" ($auth.allowedOrigins | default (list))
    "sessionTTL" (toString ($auth.sessionTTL | default "168h"))
    "previewMode" ($auth.previewMode | default false)
    "allowlist" (dict
      "emailDomains" ($auth.allowlist.emailDomains | default (list))
      "githubOrgs" ($auth.allowlist.githubOrgs | default (list))
      "defaultRole" (toString ($auth.allowlist.defaultRole | default "viewer")))
    "sso" (dict
      "google" (dict "enabled" $auth.sso.google.enabled "issuerURL" (toString ($auth.sso.google.issuerURL | default "")))
      "gitlab" (dict "enabled" $auth.sso.gitlab.enabled "issuerURL" (toString ($auth.sso.gitlab.issuerURL | default "")))
      "github" (dict "enabled" $auth.sso.github.enabled)))
  "providers" $providers
  "agent" (dict
    "namespace" .Values.agents.namespace
    "runnerImage" (include "frankie.image" (list . "runner"))
    "verifierImage" (include "frankie.image" (list . "verifier"))
    "runtimeClass" .Values.agents.runtimeClassName
    "serviceAccount" .Values.agents.serviceAccountName
    "egressProxyURL" (printf "http://%s-egress-proxy.%s.svc:%v" $full .Release.Namespace .Values.egressProxy.port)
    "cpu" (toString $coder.cpu) "memory" (toString $coder.memory)
    "cpuRequest" (toString (dig "requests" "cpu" "" .Values.podResources.coder))
    "reviewerCPURequest" (toString (dig "reviewer" "requests" "cpu" "" .Values.podResources))
    "reviewerMemory" (toString (dig "reviewer" "limits" "memory" "" .Values.podResources))
    "verifierCPURequest" (toString (dig "verifier" "requests" "cpu" "" .Values.podResources))
    "verifierMemory" (toString (dig "verifier" "limits" "memory" "" .Values.podResources))
    "workspaceSize" $a.workspaceSize "podDeadline" $a.podDeadline
    "gitProxyURL" (printf "http://%s-controlplane.%s.svc:%v" $full .Release.Namespace .Values.controlPlane.gitProxyPort)
    "gatewayURL" (printf "http://%s-llm-gateway.%s.svc:%v" $full .Release.Namespace .Values.llmGateway.port)
    "model" $a.model "budgetUSD" $a.budgetUSD "issueBudgetUSD" $a.issueBudgetUSD
    "sessionTimeout" $a.sessionTimeout "idleTimeout" $a.idleTimeout
    "authorName" $a.authorName "authorEmail" $a.authorEmail)
  "podMax" (dict
    "cpu" (toString (dig "max" "cpu" $coder.cpu .Values.podResources))
    "memory" (toString (dig "max" "memory" $coder.memory .Values.podResources)))
  "gate" (dict
    "commands" $gate.commands "deadline" $gate.deadline "workspaceSize" $gate.workspaceSize
    "cpu" (toString $gateLimits.cpu) "memory" (toString $gateLimits.memory)
    "cpuRequest" (toString (dig "requests" "cpu" "" .Values.podResources.commandGate)))
  "sandboxEnv" (include "frankie.sandboxEnv" . | fromJson)
  "sandboxNodeSelector" .Values.agents.nodeSelector
  "sandboxTolerations" .Values.agents.tolerations
  "sandboxGuestMemoryHeadroom" (toString (.Values.agents.guestMemoryHeadroom | default ""))
  "services" (dict
    "maxPerPod" .Values.controlPlane.services.maxPerPod
    "cpu" (toString .Values.controlPlane.services.cpu) "memory" (toString .Values.controlPlane.services.memory))
  "toolchains" (dict
    "registryURL" (printf "http://%s-registry.%s.svc:%v" $full .Release.Namespace $tc.registry.port)
    "pushHost" (printf "%s-registry.%s.svc:%v" $full .Release.Namespace $tc.registry.port)
    "pullHost" (printf "localhost:%v" $tc.registry.nodePort)
    "namespace" $tc.build.namespace
    "runtimeClass" $.Values.agents.runtimeClassName
    "serviceAccount" $tc.build.serviceAccountName
    "egressProxyURL" (printf "http://%s-egress-proxy.%s.svc:%v" $full .Release.Namespace .Values.egressProxy.port)
    "cpu" (toString $tc.build.limits.cpu) "memory" (toString $tc.build.limits.memory)
    "cpuRequest" (toString (dig "requests" "cpu" "" $tc.build))
    "scratchSize" $tc.build.scratchSize "deadline" $tc.build.deadline
    "collect" (dict
      "interval" (toString (dig "collect" "interval" "" $tc.registry))
      "minAge" (toString (dig "collect" "minAge" "" $tc.registry))
      "keep" (int (dig "collect" "keep" 0 $tc.registry))
      "registryNamespace" .Release.Namespace
      "registryDeployment" (printf "%s-registry" $full)))
-}}
{{- toPrettyJson $cfg -}}
{{- end -}}

{{/* Where the control plane mounts the object store's volume (objectStore.kind fs). */}}
{{- define "frankie.objectStoreDir" -}}
/var/lib/frankie/objects
{{- end -}}

{{/* The control plane's objectStore configuration as JSON, checked at render time (D245). */}}
{{- define "frankie.objectStoreConfig" -}}
{{- $o := .Values.objectStore -}}
{{- if not (has $o.kind (list "none" "fs" "s3")) -}}
{{- fail (printf "objectStore.kind %q must be none, fs or s3" $o.kind) -}}
{{- end -}}
{{- $c := dict "kind" $o.kind -}}
{{- if eq $o.kind "fs" -}}
{{- $_ := set $c "dir" (include "frankie.objectStoreDir" .) -}}
{{- else if eq $o.kind "s3" -}}
{{- $_ := set $c "endpoint" (required "objectStore.endpoint is required with kind s3" $o.endpoint) -}}
{{- $_ := set $c "region" (required "objectStore.region is required with kind s3" $o.region) -}}
{{- $_ := set $c "bucket" (required "objectStore.bucket is required with kind s3" $o.bucket) -}}
{{- $_ := set $c "pathStyle" (default false $o.pathStyle) -}}
{{- $_ := required "objectStore.existingSecret (keys accessKey, secretKey) is required with kind s3" $o.existingSecret -}}
{{- end -}}
{{- toJson $c -}}
{{- end -}}

{{/* Environment variable of the control plane holding a seeded provider's API key, e.g. FRANKIE_PROVIDER_KEY_OPENROUTER. */}}
{{- define "frankie.providerSeedKeyEnv" -}}
{{- printf "FRANKIE_PROVIDER_KEY_%s" (. | replace "-" "_" | upper) -}}
{{- end -}}

{{/* Prisma settings for LiteLLM: no update check, a writable home for its cache. */}}
{{- define "frankie.llmGatewayPrismaEnv" -}}
- name: CHECKPOINT_DISABLE
  value: "1"
- name: PRISMA_HIDE_UPDATE_MESSAGE
  value: "1"
- name: HOME
  value: /tmp
{{- end -}}


{{/* Egress rule letting a sandbox pod reach the Go module proxy (D37), if enabled. */}}
{{- define "frankie.goModuleProxyEgress" -}}
{{- if .Values.goModuleProxy.enabled }}
- to:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: {{ .Release.Namespace }}
      podSelector:
        matchLabels:
          {{- include "frankie.componentLabels" (list . "athens") | nindent 10 }}
  ports:
    - port: {{ .Values.goModuleProxy.port }}
      protocol: TCP
{{- end }}
{{- end -}}

{{/* Environment for every sandbox pod (agents, gates, toolchain builds). */}}
{{- define "frankie.sandboxEnv" -}}
{{- $env := dict -}}
{{- if .Values.goModuleProxy.enabled -}}
{{- $_ := set $env "GOPROXY" (printf "http://%s-athens.%s.svc:%v" (include "frankie.fullname" .) .Release.Namespace .Values.goModuleProxy.port) -}}
{{- end -}}
{{- toJson $env -}}
{{- end -}}

{{/* Node placement for platform pods (not agent, gate or build pods): platform.nodeSelector and platform.tolerations. Renders nothing when both are empty. */}}
{{- define "frankie.platformScheduling" -}}
{{- with .Values.platform.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.platform.tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}

{{/* storageClassName for every claim, from persistence.storageClassName; nothing (the cluster's default class) when empty. */}}
{{- define "frankie.storageClassName" -}}
{{- with .Values.persistence.storageClassName }}
storageClassName: {{ . | quote }}
{{- end }}
{{- end -}}
