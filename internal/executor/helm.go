package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Mtze/simple-cd/internal/repoconfig"
	"go.yaml.in/yaml/v3"
)

func (x *executor) helmDeploy(ctx context.Context, h *HelmSpec) error {
	if h.Namespace == "" || h.Release == "" || h.Chart == "" || h.Version == "" {
		return fmt.Errorf("helm spec needs namespace, release, chart and version")
	}
	if err := x.useCluster(ctx); err != nil {
		return err
	}

	host, _, _ := strings.Cut(repoconfig.ChartRef(h.Chart), "/")
	var plain []string
	if slices.Contains(x.opts.PlainHTTP, host) {
		plain = []string{"--plain-http"}
	}

	user, err := x.secretKey(ctx, "registry_username", false)
	if err != nil {
		return err
	}
	if user != "" {
		pass, err := x.secretKey(ctx, "registry_password", true)
		if err != nil {
			return err
		}
		x.logf("==> Logging in to registry %s", host)
		args := append([]string{"registry", "login", host, "--username", user, "--password-stdin"}, plain...)
		if err := x.run(ctx, "", pass, "helm", args...); err != nil {
			return err
		}
	}

	if h.Preview {
		if err := x.ensurePreviewNamespace(ctx, h); err != nil {
			return err
		}
	}

	x.logf("==> Building values")
	var secretValues map[string]any
	raw, err := x.secretKey(ctx, "values", false)
	if err != nil {
		return err
	}
	if raw != "" {
		if secretValues, err = repoconfig.ParseValues([]byte(raw)); err != nil {
			// The YAML error could quote secret content, so leave it out.
			return fmt.Errorf("vault secret %q: key \"values\" is not valid YAML", x.opts.Layout.Target(x.spec.TargetID))
		}
	}
	values, err := yaml.Marshal(repoconfig.Merge(h.Values, secretValues, h.Set))
	if err != nil {
		return fmt.Errorf("encode values: %w", err)
	}
	valuesFile, err := x.writeSecret("values.yaml", values)
	if err != nil {
		return err
	}

	timeout := h.Timeout
	if timeout == "" {
		timeout = "10m"
	}
	x.logf("==> helm upgrade --install %s %s --version %s --namespace %s", h.Release, h.Chart, h.Version, h.Namespace)
	args := append([]string{"upgrade", "--install", h.Release, h.Chart,
		"--version", h.Version, "--namespace", h.Namespace,
		"--values", valuesFile, "--wait", "--timeout", timeout}, plain...)
	return x.run(ctx, "", "", "helm", args...)
}

func (x *executor) helmTeardown(ctx context.Context, h *HelmSpec) error {
	if !h.Preview {
		return fmt.Errorf("teardown is only supported for preview namespaces")
	}
	want := x.previewLabels(h)
	if h.Namespace == "" || h.Release == "" || len(want) == 0 {
		return fmt.Errorf("teardown needs namespace, release and labels")
	}
	if err := x.useCluster(ctx); err != nil {
		return err
	}
	x.logf("==> Checking namespace %s", h.Namespace)
	labels, exists, err := x.namespaceLabels(ctx, h.Namespace)
	if err != nil {
		return err
	}
	if !exists {
		x.logf("Namespace %s does not exist, nothing to do", h.Namespace)
		return nil
	}
	if !labelsMatch(labels, x.owner(want)) {
		return fmt.Errorf("namespace %s exists and is not managed by simple-cd, refusing to delete it", h.Namespace)
	}
	x.logf("==> helm uninstall %s --namespace %s", h.Release, h.Namespace)
	if err := x.run(ctx, "", "", "helm", "uninstall", h.Release, "--namespace", h.Namespace, "--ignore-not-found"); err != nil {
		return err
	}
	x.logf("==> Deleting namespace %s", h.Namespace)
	return x.run(ctx, "", "", "kubectl", "delete", "namespace", h.Namespace, "--wait=false")
}

// useCluster points helm and kubectl at the target cluster. A push Job
// writes the kubeconfig from Vault; an agent uses its pod's service account.
func (x *executor) useCluster(ctx context.Context) error {
	// Registry logins hold credentials too, so keep them in the secrets dir instead of HOME.
	x.env = append(x.env, "HELM_REGISTRY_CONFIG="+x.opts.SecretsDir+"/registry.json")
	if x.opts.Agent != nil {
		return nil
	}
	x.logf("==> Reading cluster credentials")
	kubeconfig, err := x.secretKey(ctx, "kubeconfig", true)
	if err != nil {
		return err
	}
	p, err := x.writeSecret("kubeconfig", []byte(kubeconfig))
	if err != nil {
		return err
	}
	x.env = append(x.env, "KUBECONFIG="+p)
	return nil
}

// previewLabels are the labels of a preview namespace. An agent sets the
// ownership labels itself instead of trusting the spec, so a server cannot
// make it adopt or delete a namespace of another target.
func (x *executor) previewLabels(h *HelmSpec) map[string]string {
	if x.opts.Agent == nil {
		return h.Labels
	}
	out := map[string]string{}
	if pr := h.Labels["cd/pr"]; pr != "" {
		out["cd/pr"] = pr
	}
	out["cd/managed"] = "true"
	out["cd/target"] = x.spec.TargetID
	if lvl := x.opts.Agent.PreviewPodSecurity; lvl != "" {
		out["pod-security.kubernetes.io/enforce"] = lvl
	}
	return out
}

// owner returns the labels an existing namespace must carry to be ours. A
// push Job compares all labels from the spec, as before; an agent only its
// ownership labels, because the Pod Security level may change between
// releases of the agent chart.
func (x *executor) owner(labels map[string]string) map[string]string {
	if x.opts.Agent == nil {
		return labels
	}
	return map[string]string{"cd/managed": labels["cd/managed"], "cd/target": labels["cd/target"]}
}

// ensurePreviewNamespace creates the namespace with our labels. An existing
// namespace must already carry them: we never adopt a foreign namespace.
func (x *executor) ensurePreviewNamespace(ctx context.Context, h *HelmSpec) error {
	labels := x.previewLabels(h)
	if len(labels) == 0 {
		return fmt.Errorf("preview deploy needs namespace labels")
	}
	x.logf("==> Ensuring preview namespace %s", h.Namespace)
	have, exists, err := x.namespaceLabels(ctx, h.Namespace)
	if err != nil {
		return err
	}
	if exists && !labelsMatch(have, x.owner(labels)) {
		return fmt.Errorf("namespace %s exists and is not managed by simple-cd", h.Namespace)
	}
	if !exists {
		manifest, _ := json.Marshal(map[string]any{
			"apiVersion": "v1",
			"kind":       "Namespace",
			"metadata":   map[string]any{"name": h.Namespace, "labels": labels},
		})
		// create, not apply: if someone else created it in the meantime we fail
		// instead of adopting it, and an agent may not update namespaces.
		if err := x.run(ctx, "", string(manifest), "kubectl", "create", "-f", "-"); err != nil {
			return err
		}
	}
	if x.opts.Agent != nil {
		return x.bindAgent(ctx, h.Namespace)
	}
	return nil
}

// bindAgent gives the agent admin rights inside its preview namespace. Its
// cluster role only lets it create namespaces and this one binding, so all
// other rights, reads included, stay inside its own preview namespaces.
func (x *executor) bindAgent(ctx context.Context, ns string) error {
	a := x.opts.Agent
	out, err := x.output(ctx, "kubectl", "auth", "can-i", "create", "deployments.apps", "--namespace", ns)
	if err == nil && strings.TrimSpace(string(out)) == "yes" {
		return nil
	}
	x.logf("==> Binding the target agent to admin in %s", ns)
	manifest, _ := json.Marshal(map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1",
		"kind":       "RoleBinding",
		"metadata":   map[string]any{"name": "simple-cd-agent", "namespace": ns},
		"roleRef":    map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "admin"},
		"subjects":   []any{map[string]any{"kind": "ServiceAccount", "name": a.ServiceAccount, "namespace": a.Namespace}},
	})
	return x.run(ctx, "", string(manifest), "kubectl", "create", "-f", "-")
}

func (x *executor) namespaceLabels(ctx context.Context, ns string) (map[string]string, bool, error) {
	out, err := x.output(ctx, "kubectl", "get", "namespace", ns, "-o", "json", "--ignore-not-found")
	if err != nil {
		return nil, false, err
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return nil, false, nil
	}
	var obj struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(out, &obj); err != nil {
		return nil, false, fmt.Errorf("parse namespace %s: %w", ns, err)
	}
	return obj.Metadata.Labels, true, nil
}

func labelsMatch(have, want map[string]string) bool {
	for k, v := range want {
		if got, ok := have[k]; !ok || got != v {
			return false
		}
	}
	return true
}
