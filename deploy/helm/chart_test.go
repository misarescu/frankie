package helm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// object is one rendered manifest.
type object struct {
	Kind      string
	Name      string
	Namespace string
	Doc       map[string]any
}

// clusterScoped are the kinds that live outside any namespace, so two releases
// on one cluster would share them.
var clusterScoped = []string{
	"Namespace", "ClusterRole", "ClusterRoleBinding", "PriorityClass", "RuntimeClass",
	"StorageClass", "PersistentVolume", "CustomResourceDefinition", "IngressClass",
	"ValidatingWebhookConfiguration", "MutatingWebhookConfiguration", "APIService",
}

// render runs helm template for release in namespace ns and returns its objects;
// an object without a namespace is in ns, a cluster-scoped one in none.
func render(t *testing.T, release, ns string, args ...string) []object {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("CI") == "" {
			t.Skip("helm not on PATH (run through mise)")
		}
		t.Fatal("helm not on PATH")
	}
	cmd := exec.CommandContext(t.Context(), "helm", append([]string{"template", release, "frankie", "-n", ns, "--set", "images.tag=sha-test"}, args...)...)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("helm template %s: %v\n%s", release, err, stderr.String())
	}
	var objs []object
	for doc := range strings.SplitSeq(out.String(), "\n---") {
		var m map[string]any
		if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
			t.Fatalf("parse rendered manifest: %v\n%s", err, doc)
		}
		if len(m) == 0 {
			continue
		}
		meta, _ := m["metadata"].(map[string]any)
		o := object{Kind: fmt.Sprint(m["kind"]), Name: fmt.Sprint(meta["name"]), Doc: m}
		if !slices.Contains(clusterScoped, o.Kind) {
			o.Namespace = ns
			if n, ok := meta["namespace"].(string); ok && n != "" {
				o.Namespace = n
			}
		}
		objs = append(objs, o)
	}
	return objs
}

// production renders the factory as Kapsule runs it: values.yaml and the
// concrete profile, release frankie in namespace frankie.
func production(t *testing.T) []object {
	return render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml")
}

// preview renders change request 7's preview as D131 describes it: the concrete
// profile, the preview profile, and what the ResourceSet sets per preview,
// which creates the namespaces itself (D138).
func preview(t *testing.T, args ...string) []object {
	return render(t, "frankie-pr-7", "frankie-pr-7", append([]string{
		"-f", "frankie/values-concrete.yaml",
		"-f", "frankie/values-preview.yaml",
		"--set", "namespaces.create=false",
		"--set", "agents.namespace=frankie-pr-7-agents",
		"--set", "toolchains.build.namespace=frankie-pr-7-build",
		"--set", "toolchains.registry.nodePort=30510",
		"--set-json", `controlPlane.repos=[{"name":"misarescu/frankie-dummy","upstream":"https://github.com/misarescu/frankie-dummy.git","keyPrefix":"pr7dum","baseBranch":"e2e/pr-7"}]`,
		"--set", "controlPlane.intake.label=e2e-pr-7",
	}, args...)...)
}

// nodePorts lists every NodePort the objects' Services claim.
func nodePorts(objs []object) []string {
	var ports []string
	for _, o := range objs {
		if o.Kind != "Service" {
			continue
		}
		spec, _ := o.Doc["spec"].(map[string]any)
		ps, _ := spec["ports"].([]any)
		for _, p := range ps {
			if np, ok := p.(map[string]any)["nodePort"]; ok {
				ports = append(ports, fmt.Sprint(np))
			}
		}
	}
	return ports
}

// D131 (4), D138: a preview creates nothing cluster-wide, not even its
// namespaces, which the ResourceSet creates; production creates its own.
func TestPreviewCreatesNothingClusterScoped(t *testing.T) {
	for _, o := range preview(t) {
		if slices.Contains(clusterScoped, o.Kind) {
			t.Errorf("preview renders cluster-scoped %s %q", o.Kind, o.Name)
		}
	}
	var namespaces []string
	for _, o := range production(t) {
		if o.Kind == "Namespace" {
			namespaces = append(namespaces, o.Name)
		}
	}
	slices.Sort(namespaces)
	if want := []string{"frankie-agents", "frankie-build"}; !slices.Equal(namespaces, want) {
		t.Errorf("production creates namespaces %v, want %v", namespaces, want)
	}
}

// D138: the previews' Helm service account is bound only in the preview's three
// namespaces, to a role granting these kinds (misarescu/frankie-cd,
// apps/kapsule/frankie-previews/rbac.yaml). A preview object elsewhere, or of
// another kind, fails here rather than in the preview.
func TestPreviewStaysWithinItsDeployerRole(t *testing.T) {
	granted := []string{
		"ConfigMap", "Secret", "Service", "ServiceAccount", "Pod",
		"Deployment", "StatefulSet", "Job",
		"NetworkPolicy", "Role", "RoleBinding",
	}
	namespaces := []string{"frankie-pr-7", "frankie-pr-7-agents", "frankie-pr-7-build"}
	for _, o := range preview(t) {
		if !slices.Contains(granted, o.Kind) {
			t.Errorf("preview renders %s %q, which its deployer role does not grant", o.Kind, o.Name)
		}
		if !slices.Contains(namespaces, o.Namespace) {
			t.Errorf("preview renders %s %q in namespace %q, outside %v", o.Kind, o.Name, o.Namespace, namespaces)
		}
	}
}

// D131 (1), (3): a preview beside production on one cluster shares no object
// and no NodePort with it.
func TestPreviewBesideProductionSharesNothing(t *testing.T) {
	key := func(o object) string { return o.Kind + " " + o.Namespace + "/" + o.Name }
	prod := map[string]bool{}
	for _, o := range production(t) {
		prod[key(o)] = true
	}
	pre := preview(t)
	for _, o := range pre {
		if prod[key(o)] {
			t.Errorf("production and the preview both render %s", key(o))
		}
	}
	for _, p := range nodePorts(pre) {
		if slices.Contains(nodePorts(production(t)), p) {
			t.Errorf("production and the preview both claim NodePort %s", p)
		}
	}
}

// D131 (2): a preview keeps nothing beyond its pods; production keeps its claims.
func TestPreviewKeepsNoVolumeClaims(t *testing.T) {
	claims := func(objs []object) []string {
		var out []string
		for _, o := range objs {
			if o.Kind == "PersistentVolumeClaim" {
				out = append(out, o.Name)
			}
			if spec, _ := o.Doc["spec"].(map[string]any); o.Kind == "StatefulSet" && spec["volumeClaimTemplates"] != nil {
				out = append(out, o.Name+" (volumeClaimTemplates)")
			}
		}
		return out
	}
	if got := claims(preview(t)); len(got) != 0 {
		t.Errorf("preview claims volumes: %v", got)
	}
	if got := claims(production(t)); len(got) != 5 {
		t.Errorf("production claims %v, want Postgres, Temporal, the registry, the Go module proxy and the object store", got)
	}
}

// D131 (2): a preview runs no web UI; production does.
func TestPreviewRunsNoWebUI(t *testing.T) {
	hasWeb := func(objs []object) bool {
		return slices.ContainsFunc(objs, func(o object) bool { return o.Kind == "Deployment" && strings.HasSuffix(o.Name, "-web") })
	}
	if hasWeb(preview(t)) {
		t.Error("preview renders the web UI")
	}
	if !hasWeb(production(t)) {
		t.Error("production renders no web UI")
	}
}

// D136: verification pods reach stages by namespace name, or by labels for
// the previews of the factory, each in its own namespace; an entry needs
// exactly one of them.
func TestVerifyStageEgress(t *testing.T) {
	objs := render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml",
		"--set-json", `agents.verify.stageEgress=[{"namespace":"tailscale","ports":[80]},{"namespaceLabels":{"frankie.dev/preview":"true"},"ports":[8080]}]`)
	i := slices.IndexFunc(objs, func(o object) bool { return o.Kind == "NetworkPolicy" && o.Name == "verify" })
	if i < 0 {
		t.Fatal("no NetworkPolicy verify")
	}
	b, err := yaml.Marshal(objs[i].Doc["spec"])
	if err != nil {
		t.Fatal(err)
	}
	spec := string(b)
	for _, want := range []string{"kubernetes.io/metadata.name: tailscale", "port: 80\n", "frankie.dev/preview: \"true\"", "port: 8080"} {
		if !strings.Contains(spec, want) {
			t.Errorf("verify NetworkPolicy lacks %q:\n%s", want, spec)
		}
	}

	for name, entry := range map[string]string{
		"neither": `[{"ports":[80]}]`,
		"both":    `[{"namespace":"tailscale","namespaceLabels":{"a":"b"},"ports":[80]}]`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := exec.LookPath("helm"); err != nil {
				t.Skip("helm not on PATH")
			}
			cmd := exec.CommandContext(t.Context(), "helm", "template", "frankie", "frankie", "--set", "images.tag=sha-test",
				"-f", "frankie/values-concrete.yaml", "--set-json", "agents.verify.stageEgress="+entry)
			if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "give a namespace or namespaceLabels") {
				t.Errorf("helm template = %v:\n%s", err, out)
			}
		})
	}
}

// D131 (4), D133: the gateway admits the extra peers it is given (production:
// the previews' gateways) and may reach the extra destinations (a preview: the
// gateway it chains to).
func TestGatewayExtraPeers(t *testing.T) {
	objs := render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml",
		"--set-json", `llmGateway.ingressFrom=[{"namespaceSelector":{"matchLabels":{"frankie.dev/preview":"true"}},"podSelector":{"matchLabels":{"app.kubernetes.io/component":"llm-gateway"}}}]`,
		"--set-json", `llmGateway.egressTo=[{"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"frankie"}}}],"ports":[{"port":4000,"protocol":"TCP"}]}]`)
	i := slices.IndexFunc(objs, func(o object) bool { return o.Kind == "NetworkPolicy" && o.Name == "frankie-llm-gateway" })
	if i < 0 {
		t.Fatal("no NetworkPolicy frankie-llm-gateway")
	}
	b, err := yaml.Marshal(objs[i].Doc["spec"])
	if err != nil {
		t.Fatal(err)
	}
	spec := string(b)
	for _, want := range []string{"frankie.dev/preview: \"true\"", "kubernetes.io/metadata.name: frankie\n", "port: 4000"} {
		if !strings.Contains(spec, want) {
			t.Errorf("gateway NetworkPolicy lacks %q:\n%s", want, spec)
		}
	}
	// Without extra peers the policy admits its agents, a Verify run's agents
	// (M20, D249) and the control plane only.
	objs = production(t)
	i = slices.IndexFunc(objs, func(o object) bool { return o.Kind == "NetworkPolicy" && o.Name == "frankie-llm-gateway" })
	ingress := objs[i].Doc["spec"].(map[string]any)["ingress"].([]any)
	if from := ingress[0].(map[string]any)["from"].([]any); len(from) != 3 {
		t.Errorf("production gateway admits %d peers, want 3 (agents, verify agents, control plane)", len(from))
	}
}

// D146, D147: production keeps previewMode off and omits FRANKIE_API_TOKEN;
// previews enable previewMode; optional web.ingress routes only to frankie-web.
func TestAuthAndPublicAccessChart(t *testing.T) {
	findEnv := func(objs []object, envName string) bool {
		for _, o := range objs {
			if o.Kind != "Deployment" || !strings.HasSuffix(o.Name, "-controlplane") {
				continue
			}
			b, _ := yaml.Marshal(o.Doc["spec"])
			return strings.Contains(string(b), "name: "+envName+"\n")
		}
		return false
	}

	prod := production(t)
	if findEnv(prod, "FRANKIE_API_TOKEN") {
		t.Error("production mounts FRANKIE_API_TOKEN; only previews should")
	}
	if !findEnv(prod, "FRANKIE_AUTH_STATE_KEY") {
		t.Error("production lacks FRANKIE_AUTH_STATE_KEY")
	}

	pre := preview(t)
	if !findEnv(pre, "FRANKIE_API_TOKEN") {
		t.Error("preview lacks FRANKIE_API_TOKEN for previewMode")
	}

	withIngress := render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml",
		"--set", "web.ingress.enabled=true",
		"--set", "web.ingress.host=frankie.example.com",
		"--set", "web.ingress.tlsSecretName=frankie-tls")
	i := slices.IndexFunc(withIngress, func(o object) bool { return o.Kind == "Ingress" && o.Name == "frankie-web" })
	if i < 0 {
		t.Fatal("no Ingress frankie-web when web.ingress.enabled=true")
	}
	b, _ := yaml.Marshal(withIngress[i].Doc["spec"])
	spec := string(b)
	if !strings.Contains(spec, "name: frankie-web") || strings.Contains(spec, "controlplane") {
		t.Errorf("Ingress should target only frankie-web:\n%s", spec)
	}

	// Refuses previewMode + publicURL at render time.
	if _, err := exec.LookPath("helm"); err == nil {
		cmd := exec.CommandContext(t.Context(), "helm", "template", "frankie", "frankie", "--set", "images.tag=sha-test",
			"--set", "controlPlane.auth.previewMode=true", "--set", "controlPlane.auth.publicURL=https://frankie.example.com")
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "previewMode") {
			t.Errorf("expected helm failure for previewMode + publicURL, got %v:\n%s", err, out)
		}
	}
}

// M11: FRANKIE_CREDENTIALS_KEY defaults to frankie-controlplane/credentials-key
// and supports an external Secret override (e.g. Scaleway Secret Manager).
func TestCredentialsKeyChart(t *testing.T) {
	cpSpec := func(objs []object) string {
		for _, o := range objs {
			if o.Kind == "Deployment" && strings.HasSuffix(o.Name, "-controlplane") {
				b, _ := yaml.Marshal(o.Doc["spec"])
				return string(b)
			}
		}
		return ""
	}

	prodSpec := cpSpec(production(t))
	if !strings.Contains(prodSpec, "name: FRANKIE_CREDENTIALS_KEY") || !strings.Contains(prodSpec, "key: credentials-key") {
		t.Errorf("production deployment missing default FRANKIE_CREDENTIALS_KEY:\n%s", prodSpec)
	}

	ext := render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml",
		"--set", "controlPlane.credentialsKeySecret=frankie-scw-cred-key")
	extSpec := cpSpec(ext)
	if !strings.Contains(extSpec, "name: frankie-scw-cred-key") || !strings.Contains(extSpec, "key: key") {
		t.Errorf("external credentialsKeySecret not mounted:\n%s", extSpec)
	}
}

// M12 (D152, D155): the webhook receiver is off by default; enabled, it is a
// Deployment of the control plane image running /webhooks that only the listed
// peers reach and that reaches only DNS and Postgres.
func TestWebhooksChart(t *testing.T) {
	has := func(objs []object, kind, name string) *object {
		i := slices.IndexFunc(objs, func(o object) bool { return o.Kind == kind && o.Name == name })
		if i < 0 {
			return nil
		}
		return &objs[i]
	}
	spec := func(o *object) string {
		b, _ := yaml.Marshal(o.Doc["spec"])
		return string(b)
	}

	for _, o := range production(t) {
		if strings.HasSuffix(o.Name, "-webhooks") {
			t.Errorf("%s %s rendered with webhooks.enabled=false", o.Kind, o.Name)
		}
	}

	on := render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml",
		"--set", "webhooks.enabled=true",
		"--set", "webhooks.publicURL=https://hooks.example.com",
		"--set-json", `webhooks.ingressFrom=[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"cloudflared"}}}]`)
	dep := has(on, "Deployment", "frankie-webhooks")
	if dep == nil {
		t.Fatal("no Deployment frankie-webhooks when webhooks.enabled=true")
	}
	d := spec(dep)
	for _, want := range []string{"- /webhooks", "--listen=:8082", "frankie-controlplane:sha-test", "name: FRANKIE_CREDENTIALS_KEY", "key: credentials-key", "automountServiceAccountToken: false"} {
		if !strings.Contains(d, want) {
			t.Errorf("Deployment lacks %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "FRANKIE_GITPROXY_KEY") || strings.Contains(d, "FRANKIE_GITHUB_TOKEN") {
		t.Errorf("the receiver mounts secrets it does not need:\n%s", d)
	}
	if svc := has(on, "Service", "frankie-webhooks"); svc == nil || !strings.Contains(spec(svc), "port: 8082") {
		t.Errorf("Service frankie-webhooks missing or not on 8082: %v", svc)
	}
	np := has(on, "NetworkPolicy", "frankie-webhooks")
	if np == nil {
		t.Fatal("no NetworkPolicy frankie-webhooks")
	}
	n := spec(np)
	if !strings.Contains(n, "cloudflared") || strings.Contains(n, "kube-apiserver") || strings.Count(n, "port: 5432") != 1 {
		t.Errorf("NetworkPolicy should admit the listed peers and reach only DNS and Postgres:\n%s", n)
	}
	if pg := has(on, "NetworkPolicy", "frankie-postgres"); pg == nil || !strings.Contains(spec(pg), "webhooks") {
		t.Error("Postgres does not admit the receiver")
	}
	if cm := has(on, "ConfigMap", "frankie-controlplane-config"); cm == nil || !strings.Contains(fmt.Sprint(cm.Doc["data"]), "https://hooks.example.com") {
		t.Error("the control plane's config lacks webhooks.publicURL")
	}

	// The control plane would register webhooks no receiver serves.
	if _, err := exec.LookPath("helm"); err == nil {
		cmd := exec.CommandContext(t.Context(), "helm", "template", "frankie", "frankie", "--set", "images.tag=sha-test",
			"--set", "webhooks.publicURL=https://hooks.example.com")
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "webhooks.enabled") {
			t.Errorf("expected helm failure for publicURL without enabled, got %v:\n%s", err, out)
		}
	}
}

// M14, D166: the gateway's config lists no models and stores them in its
// database; llmGateway.providers only seed the control plane, which gets each
// key from the provider's Secret as an optional variable; the gateway holds no
// provider key from the chart.
func TestProviderSeedChart(t *testing.T) {
	cp := func(objs []object) (config map[string]any, env string) {
		for _, o := range objs {
			switch {
			case o.Kind == "ConfigMap" && strings.HasSuffix(o.Name, "-controlplane-config"):
				raw, _ := o.Doc["data"].(map[string]any)["config.json"].(string)
				if err := json.Unmarshal([]byte(raw), &config); err != nil {
					t.Fatal(err)
				}
			case o.Kind == "Deployment" && strings.HasSuffix(o.Name, "-controlplane"):
				b, _ := yaml.Marshal(o.Doc["spec"])
				env = string(b)
			}
		}
		return config, env
	}
	gatewayConfig := func(objs []object) string {
		for _, o := range objs {
			if o.Kind == "ConfigMap" && o.Name == "frankie-llm-gateway" {
				return fmt.Sprint(o.Doc["data"].(map[string]any)["config.yaml"])
			}
		}
		return ""
	}
	gatewaySpec := func(objs []object) string {
		for _, o := range objs {
			if o.Kind == "Deployment" && o.Name == "frankie-llm-gateway" {
				b, _ := yaml.Marshal(o.Doc["spec"])
				return string(b)
			}
		}
		return ""
	}

	prod := production(t)
	if gw := gatewayConfig(prod); strings.Contains(gw, "model_list") || strings.Contains(gw, "api_key") || !strings.Contains(gw, "store_model_in_db: true") {
		t.Errorf("the gateway config should store models in its database and list none:\n%s", gw)
	}
	if spec := gatewaySpec(prod); strings.Contains(spec, "_API_KEY") || strings.Contains(spec, "frankie-anthropic") {
		t.Errorf("the gateway still takes provider keys from Secrets:\n%s", spec)
	}
	config, env := cp(prod)
	seeds, _ := config["providers"].([]any)
	if len(seeds) != 2 {
		t.Fatalf("providers = %v, want the two the concrete profile lists", config["providers"])
	}
	or := seeds[1].(map[string]any)
	models := or["models"].([]any)
	if or["name"] != "openrouter" || or["kind"] != "openrouter" || or["keyEnv"] != "FRANKIE_PROVIDER_KEY_OPENROUTER" || len(models) != 4 ||
		models[0].(map[string]any)["id"] != "openai/gpt-5.6-terra" || models[0].(map[string]any)["inputUSDPerMTok"] != float64(2) || models[0].(map[string]any)["outputUSDPerMTok"] != float64(12) {
		t.Errorf("openrouter seed = %v", or)
	}
	if plain := seeds[0].(map[string]any)["models"].([]any)[0].(map[string]any); plain["id"] != "claude-opus-5-5" || plain["inputUSDPerMTok"] != nil {
		t.Errorf("a model without prices = %v", plain)
	}
	for _, want := range []string{"name: FRANKIE_PROVIDER_KEY_ANTHROPIC", "name: frankie-anthropic", "name: FRANKIE_PROVIDER_KEY_OPENROUTER", "name: frankie-openrouter", "optional: true"} {
		if !strings.Contains(env, want) {
			t.Errorf("the control plane lacks %q:\n%s", want, env)
		}
	}

	// A deployment with no providers renders, and seeds nothing.
	none := render(t, "frankie", "frankie", "--set-json", "llmGateway.providers=[]")
	if config, _ := cp(none); len(config["providers"].([]any)) != 0 {
		t.Errorf("providers = %v, want none", config["providers"])
	}

	// A preview (D131, D133) seeds a provider whose base URL is the production
	// gateway, and its key from the Secret holding the shared virtual key.
	pre := preview(t, "--set-json", `llmGateway.providers=[{"name":"anthropic","secret":"frankie-prod-gateway-key","apiBase":"http://frankie-llm-gateway.frankie.svc:4000","models":["claude-sonnet-5-5"]}]`)
	config, env = cp(pre)
	seed := config["providers"].([]any)[0].(map[string]any)
	if seed["apiBase"] != "http://frankie-llm-gateway.frankie.svc:4000" || seed["kind"] != "anthropic" || !strings.Contains(env, "name: frankie-prod-gateway-key") {
		t.Errorf("preview seed = %v\n%s", seed, env)
	}

	// Two providers cannot serve one model id (D48).
	if _, err := exec.LookPath("helm"); err == nil {
		cmd := exec.CommandContext(t.Context(), "helm", "template", "frankie", "frankie", "--set", "images.tag=sha-test", "--set-json",
			`llmGateway.providers=[{"name":"openai","secret":"a","models":["gpt-x"]},{"name":"openrouter","secret":"b","models":["gpt-x"]}]`)
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "model ids must be unique") {
			t.Errorf("expected helm failure for a model served twice, got %v:\n%s", err, out)
		}
	}
}

// A deploy that sets no images.tag takes it from the chart version Flux gives a
// chart packaged from Git, so chart and images come from one commit; a chart
// with neither fails to render.
func TestImageTagFromChartVersion(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("CI") == "" {
			t.Skip("helm not on PATH (run through mise)")
		}
		t.Fatal("helm not on PATH")
	}
	dir := t.TempDir()
	if out, err := exec.CommandContext(t.Context(), "helm", "package", "frankie", "--version", "0.1.0+c992419d9337.1", "-d", dir).CombinedOutput(); err != nil {
		t.Fatalf("helm package: %v\n%s", err, out)
	}
	for _, tc := range []struct {
		name, chart string
		args        []string
		want        string
	}{
		{"from the chart version", dir + "/frankie-0.1.0+c992419d9337.1.tgz", nil, "frankie-controlplane:sha-c992419"},
		{"images.tag wins", dir + "/frankie-0.1.0+c992419d9337.1.tgz", []string{"--set", "images.tag=sha-1234567"}, "frankie-controlplane:sha-1234567"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := exec.CommandContext(t.Context(), "helm", append([]string{"template", "frankie", tc.chart}, tc.args...)...).CombinedOutput()
			if err != nil {
				t.Fatalf("helm template: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), tc.want) || strings.Contains(string(out), ":sha-test") {
				t.Fatalf("rendered images lack %s", tc.want)
			}
		})
	}
	out, err := exec.CommandContext(t.Context(), "helm", "template", "frankie", "frankie").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "images.tag is required") {
		t.Fatalf("a chart without a commit version and without images.tag rendered: %v\n%s", err, out)
	}
}

// M20, D216, D245: Verify evidence goes on a volume of the control plane (the
// concrete profile), in a bucket, or nowhere. A preview, which keeps no claims,
// gets an emptyDir.
func TestObjectStoreChart(t *testing.T) {
	cp := func(objs []object) (config map[string]any, spec string, claims []string) {
		for _, o := range objs {
			switch {
			case o.Kind == "ConfigMap" && strings.HasSuffix(o.Name, "-controlplane-config"):
				raw, _ := o.Doc["data"].(map[string]any)["config.json"].(string)
				if err := json.Unmarshal([]byte(raw), &config); err != nil {
					t.Fatal(err)
				}
			case o.Kind == "Deployment" && strings.HasSuffix(o.Name, "-controlplane"):
				b, _ := yaml.Marshal(o.Doc["spec"])
				spec = string(b)
			case o.Kind == "PersistentVolumeClaim":
				claims = append(claims, o.Name)
			}
		}
		return config, spec, claims
	}
	store := func(config map[string]any) map[string]any {
		m, _ := config["objectStore"].(map[string]any)
		return m
	}

	// The concrete profile: a claim mounted at the directory the config names,
	// writable by the control plane's group.
	config, spec, claims := cp(production(t))
	if o := store(config); o["kind"] != "fs" || o["dir"] != "/var/lib/frankie/objects" {
		t.Errorf("concrete objectStore = %v, want fs at /var/lib/frankie/objects", o)
	}
	for _, want := range []string{"mountPath: /var/lib/frankie/objects", "claimName: frankie-objects", "fsGroup: 65532"} {
		if !strings.Contains(spec, want) {
			t.Errorf("the control plane lacks %q:\n%s", want, spec)
		}
	}
	if !slices.Contains(claims, "frankie-objects") {
		t.Errorf("claims = %v, want frankie-objects", claims)
	}
	if strings.Contains(spec, "OBJECTSTORE") {
		t.Errorf("fs takes no bucket keys:\n%s", spec)
	}
	sized := render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml", "--set", "objectStore.fs.size=20Gi", "--set", "persistence.storageClassName=keep")
	found := false
	for _, o := range sized {
		if o.Kind == "PersistentVolumeClaim" && o.Name == "frankie-objects" {
			found = true
			b, _ := yaml.Marshal(o.Doc["spec"])
			if !strings.Contains(string(b), "storage: 20Gi") || !strings.Contains(string(b), "storageClassName: keep") {
				t.Errorf("claim = %s, want 20Gi in class keep", b)
			}
		}
	}
	if !found {
		t.Error("no frankie-objects claim with objectStore.fs.size set")
	}

	// A preview keeps no claims: its store is an emptyDir.
	config, spec, claims = cp(preview(t))
	if store(config)["kind"] != "fs" || slices.Contains(claims, "frankie-pr-7-objects") || strings.Contains(spec, "frankie-pr-7-objects") ||
		!strings.Contains(spec, "name: objects") || !strings.Contains(spec, "sizeLimit: 5Gi") {
		t.Errorf("preview objectStore = %v, claims %v, spec:\n%s", store(config), claims, spec)
	}

	// A bucket: no claim, no mount, the keys from the named Secret.
	s3 := []string{"-f", "frankie/values-concrete.yaml", "--set", "objectStore.kind=s3",
		"--set", "objectStore.endpoint=https://s3.fr-par.scw.cloud", "--set", "objectStore.region=fr-par",
		"--set", "objectStore.bucket=frankie-evidence-xmischu", "--set", "objectStore.existingSecret=frankie-evidence"}
	config, spec, claims = cp(render(t, "frankie", "frankie", s3...))
	o := store(config)
	if o["kind"] != "s3" || o["endpoint"] != "https://s3.fr-par.scw.cloud" || o["region"] != "fr-par" || o["bucket"] != "frankie-evidence-xmischu" || o["pathStyle"] != false || o["dir"] != nil {
		t.Errorf("s3 objectStore = %v", o)
	}
	for _, want := range []string{"name: FRANKIE_OBJECTSTORE_ACCESS_KEY", "key: accessKey", "name: FRANKIE_OBJECTSTORE_SECRET_KEY", "key: secretKey", "name: frankie-evidence"} {
		if !strings.Contains(spec, want) {
			t.Errorf("the control plane lacks %q:\n%s", want, spec)
		}
	}
	if slices.Contains(claims, "frankie-objects") || strings.Contains(spec, "name: objects") || strings.Contains(spec, "fsGroup") {
		t.Errorf("s3 keeps a volume: claims %v, spec:\n%s", claims, spec)
	}
	config, _, _ = cp(render(t, "frankie", "frankie", append(s3, "--set", "objectStore.pathStyle=true")...))
	if store(config)["pathStyle"] != true {
		t.Errorf("pathStyle not carried: %v", store(config))
	}

	// No store: nothing mounted, nothing claimed.
	config, spec, claims = cp(render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml", "--set", "objectStore.kind=none"))
	if store(config)["kind"] != "none" || slices.Contains(claims, "frankie-objects") || strings.Contains(spec, "name: objects") || strings.Contains(spec, "OBJECTSTORE") {
		t.Errorf("kind none: %v, claims %v", store(config), claims)
	}

	// A mistake fails the render rather than the control plane's start.
	for name, args := range map[string][]string{
		"unknown kind":      {"--set", "objectStore.kind=gcs"},
		"s3 without bucket": {"--set", "objectStore.kind=s3", "--set", "objectStore.endpoint=https://e", "--set", "objectStore.region=r", "--set", "objectStore.existingSecret=s"},
		"s3 without secret": {"--set", "objectStore.kind=s3", "--set", "objectStore.endpoint=https://e", "--set", "objectStore.region=r", "--set", "objectStore.bucket=bucket"},
	} {
		out, err := exec.CommandContext(t.Context(), "helm", append([]string{"template", "frankie", "frankie", "--set", "images.tag=sha-test"}, args...)...).CombinedOutput()
		if err == nil {
			t.Errorf("%s rendered:\n%s", name, out)
		}
	}
}

// M20, D248: the control plane is told the verifier image of its own release,
// beside the runner's: the same registry and tag, or the reference an override
// names, so a Verify run never starts on a browser from another commit.
func TestVerifierImageChart(t *testing.T) {
	agent := func(objs []object) map[string]any {
		for _, o := range objs {
			if o.Kind == "ConfigMap" && strings.HasSuffix(o.Name, "-controlplane-config") {
				var config map[string]any
				raw, _ := o.Doc["data"].(map[string]any)["config.json"].(string)
				if err := json.Unmarshal([]byte(raw), &config); err != nil {
					t.Fatal(err)
				}
				a, _ := config["agent"].(map[string]any)
				return a
			}
		}
		t.Fatal("no control plane config")
		return nil
	}
	a := agent(render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml"))
	if a["runnerImage"] != "ghcr.io/misarescu/frankie-runner:sha-test" || a["verifierImage"] != "ghcr.io/misarescu/frankie-verifier:sha-test" {
		t.Errorf("images = %v, %v", a["runnerImage"], a["verifierImage"])
	}
	a = agent(render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml",
		"--set", "images.overrides.verifier=docker.io/library/frankie-verifier:dev"))
	if a["verifierImage"] != "docker.io/library/frankie-verifier:dev" || a["runnerImage"] != "ghcr.io/misarescu/frankie-runner:sha-test" {
		t.Errorf("with an override: %v, %v", a["runnerImage"], a["verifierImage"])
	}
}

// netpolSpec is the rendered spec of the named NetworkPolicy, as YAML text.
func netpolSpec(t *testing.T, objs []object, name string) string {
	t.Helper()
	i := slices.IndexFunc(objs, func(o object) bool { return o.Kind == "NetworkPolicy" && o.Name == name })
	if i < 0 {
		t.Fatalf("no NetworkPolicy %s", name)
	}
	b, err := yaml.Marshal(objs[i].Doc["spec"])
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// M20, D249: a Verify session's pod has a policy of its own: an agent's reach
// (DNS, the egress proxy, the git proxy, the LLM gateway) and the stages the
// chart lists, but no Go module proxy; only the control plane reaches it. The
// proxy and the gateway admit it, and an agent's pod does not reach the stages.
func TestVerifyAgentNetworkPolicy_M20(t *testing.T) {
	objs := render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml",
		"--set-json", `agents.verify.stageEgress=[{"namespace":"tailscale","ports":[80]},{"namespaceLabels":{"frankie.dev/preview":"true"},"ports":[8080]}]`)
	spec := netpolSpec(t, objs, "verify-agent")
	for _, want := range []string{
		"frankie.dev/role: verify-agent", "k8s-app: kube-dns", "app.kubernetes.io/component: egress-proxy", "app.kubernetes.io/component: llm-gateway",
		"app.kubernetes.io/component: controlplane", "port: 7070",
		"kubernetes.io/metadata.name: tailscale", "port: 80\n", "frankie.dev/preview: \"true\"", "port: 8080",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("verify-agent NetworkPolicy lacks %q:\n%s", want, spec)
		}
	}
	if strings.Contains(spec, "athens") || strings.Contains(spec, "go-module") {
		t.Errorf("verify-agent NetworkPolicy reaches the Go module proxy:\n%s", spec)
	}
	if agent := netpolSpec(t, objs, "agent"); strings.Contains(agent, "tailscale") || strings.Contains(agent, "frankie.dev/preview") {
		t.Errorf("the agent NetworkPolicy reaches the stages:\n%s", agent)
	}
	for _, name := range []string{"frankie-egress-proxy", "frankie-llm-gateway"} {
		if got := netpolSpec(t, objs, name); !strings.Contains(got, "frankie.dev/role: verify-agent") {
			t.Errorf("%s does not admit verify-agent pods:\n%s", name, got)
		}
	}
	// With no stage listed, the policy still renders, reaching none.
	if got := netpolSpec(t, render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml"), "verify-agent"); strings.Contains(got, "tailscale") {
		t.Errorf("verify-agent NetworkPolicy without stages:\n%s", got)
	}
}

// M20, D249: the sizing of a Verify session's pod reaches the control plane's
// config, empty unless set.
func TestVerifierPodResourcesChart_M20(t *testing.T) {
	agent := func(objs []object) map[string]any {
		for _, o := range objs {
			if o.Kind == "ConfigMap" && strings.HasSuffix(o.Name, "-controlplane-config") {
				var config map[string]any
				raw, _ := o.Doc["data"].(map[string]any)["config.json"].(string)
				if err := json.Unmarshal([]byte(raw), &config); err != nil {
					t.Fatal(err)
				}
				a, _ := config["agent"].(map[string]any)
				return a
			}
		}
		t.Fatal("no control plane config")
		return nil
	}
	a := agent(render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml"))
	if a["verifierCPURequest"] != "500m" || a["verifierMemory"] != "" {
		t.Errorf("defaults: cpu %q, memory %q", a["verifierCPURequest"], a["verifierMemory"])
	}
	a = agent(render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml", "--set", "podResources.verifier.limits.memory=4Gi"))
	if a["verifierMemory"] != "4Gi" {
		t.Errorf("verifierMemory = %q, want 4Gi", a["verifierMemory"])
	}
}

// M20.1, D263: previews.domain gives the control plane a preview proxy port, a
// Service for it and the config the control plane reads; the wildcard Ingress is
// opt-in; a domain without Frankie's public URL does not render.
func TestPreviewsChart_M20_1(t *testing.T) {
	find := func(objs []object, kind, name string) *object {
		i := slices.IndexFunc(objs, func(o object) bool { return o.Kind == kind && o.Name == name })
		if i < 0 {
			return nil
		}
		return &objs[i]
	}
	dump := func(o *object) string {
		b, _ := yaml.Marshal(o.Doc)
		return string(b)
	}

	off := render(t, "frankie", "frankie", "-f", "frankie/values-concrete.yaml")
	if find(off, "Service", "frankie-previews") != nil || find(off, "Ingress", "frankie-previews") != nil {
		t.Error("preview objects rendered without previews.domain")
	}
	if cp := find(off, "Deployment", "frankie-controlplane"); cp == nil || strings.Contains(dump(cp), "name: previews") {
		t.Error("the control plane exposes a previews port without previews.domain")
	}

	args := []string{"-f", "frankie/values-concrete.yaml", "--set", "previews.domain=xmischu.org", "--set", "controlPlane.auth.publicURL=https://frankie.xmischu.org"}
	on := render(t, "frankie", "frankie", args...)
	svc := find(on, "Service", "frankie-previews")
	if svc == nil {
		t.Fatal("no Service frankie-previews")
	}
	if s := dump(svc); !strings.Contains(s, "port: 8083") || !strings.Contains(s, "targetPort: previews") || !strings.Contains(s, "controlplane") {
		t.Errorf("Service does not reach the control plane's previews port:\n%s", s)
	}
	if cp := find(on, "Deployment", "frankie-controlplane"); cp == nil || !strings.Contains(dump(cp), "name: previews") || !strings.Contains(dump(cp), "containerPort: 8083") {
		t.Error("the control plane does not expose the previews port")
	}
	cm := find(on, "ConfigMap", "frankie-controlplane-config")
	if cm == nil {
		t.Fatal("no control plane config")
	}
	cfg := fmt.Sprint(cm.Doc["data"])
	if !strings.Contains(cfg, `"domain":"xmischu.org"`) && !strings.Contains(cfg, `"domain": "xmischu.org"`) || !strings.Contains(cfg, ":8083") {
		t.Errorf("the control plane's config lacks previews.domain and listen:\n%s", cfg)
	}
	if !strings.Contains(cfg, "upstreams") || strings.Contains(cfg, "svc.cluster.local") {
		t.Errorf("an unset previews.upstreams must reach the control plane as an empty list:\n%s", cfg)
	}
	withUp := render(t, "frankie", "frankie", append(args, "--set", "previews.upstreams[0]=goodreads-previews.stages.svc.cluster.local", "--set", "previews.upstreams[1]=*.frankie-pr-*.svc.cluster.local")...)
	if cm := find(withUp, "ConfigMap", "frankie-controlplane-config"); cm == nil || !strings.Contains(fmt.Sprint(cm.Doc["data"]), "goodreads-previews.stages.svc.cluster.local") || !strings.Contains(fmt.Sprint(cm.Doc["data"]), "*.frankie-pr-*.svc.cluster.local") {
		t.Errorf("previews.upstreams did not reach the control plane's config")
	}
	if find(on, "Ingress", "frankie-previews") != nil {
		t.Error("the wildcard Ingress rendered without previews.ingress.enabled")
	}
	// previews.maxConcurrent (D131) is untouched.
	if pc := find(on, "ConfigMap", "frankie-platform"); pc == nil || !strings.Contains(fmt.Sprint(pc.Doc["data"]), "maxConcurrent") {
		t.Error("platform config lost previews.maxConcurrent")
	}

	withIngress := render(t, "frankie", "frankie", append(args, "--set", "previews.ingress.enabled=true", "--set", "previews.ingress.tlsSecretName=wild")...)
	ing := find(withIngress, "Ingress", "frankie-previews")
	if ing == nil {
		t.Fatal("no Ingress frankie-previews")
	}
	if s := dump(ing); !strings.Contains(s, "'*.xmischu.org'") && !strings.Contains(s, `"*.xmischu.org"`) || !strings.Contains(s, "ingressClassName: traefik") || !strings.Contains(s, "secretName: wild") || !strings.Contains(s, "name: frankie-previews") {
		t.Errorf("Ingress:\n%s", s)
	}

	if _, err := exec.LookPath("helm"); err != nil {
		return
	}
	for name, set := range map[string][]string{
		"domain without publicURL": {"previews.domain=xmischu.org"},
		"ingress without domain":   {"previews.ingress.enabled=true"},
	} {
		a := []string{"template", "frankie", "frankie", "--set", "images.tag=sha-test"}
		for _, s := range set {
			a = append(a, "--set", s)
		}
		if out, err := exec.CommandContext(t.Context(), "helm", a...).CombinedOutput(); err == nil || !strings.Contains(string(out), "previews.") {
			t.Errorf("%s: expected a helm failure naming previews, got %v:\n%s", name, err, out)
		}
	}
}
