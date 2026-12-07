// Package executor runs one deploy or teardown: inside a Kubernetes Job next
// to the server (push targets) or inside a target agent at the target. It
// fetches the target's secrets from Vault itself, so secrets never pass
// through the server or etcd.
//
// Environment of the Job (push targets):
//
//	SIMPLECD_SPEC              the Spec as JSON (read by cmd/simple-cd-executor)
//	VAULT_ADDR                 Vault base URL
//	VAULT_TOKEN                token for local dev; without it Kubernetes auth is used
//	VAULT_NAMESPACE            optional Vault namespace
//	SIMPLECD_VAULT_ROLE        role for Kubernetes auth, default "simple-cd-executor"
//	SIMPLECD_VAULT_AUTH_MOUNT  auth mount, default "simple-cd-kubernetes"
//	SIMPLECD_VAULT_KV_MOUNT    KV v2 mount, default "secret"
//	SIMPLECD_VAULT_PREFIX      prefix below the mount, default "simple-cd"
//	SIMPLECD_SA_TOKEN_FILE     service account JWT, default /var/run/secrets/kubernetes.io/serviceaccount/token
//	SIMPLECD_SECRETS_DIR       where secret material is written (mode 0600), default /secrets (an in-memory emptyDir)
//	SIMPLECD_REGISTRY_PLAIN_HTTP  comma-separated registry hosts helm reaches over http (local test registries only)
//
// Every target has one secret, <mount>/<prefix>/targets/<target id>. Keys the
// executor reads from it, all optional unless the step needs them:
//
//	kubeconfig                       Helm push targets
//	values                           a YAML document merged into the Helm values
//	registry_username, registry_password   login to the chart registry
//	ssh_private_key, ssh_known_hosts, ssh_user   Compose push and Ansible targets
package executor

// Spec is everything the executor needs, minus secrets. It names no secret
// paths: the executor derives the target's path from TargetID, and an agent
// from its own Vault identity, so the server cannot point it elsewhere.
type Spec struct {
	DeploymentID int64        `json:"deploymentId"`
	Kind         string       `json:"kind"` // deploy or teardown
	Type         string       `json:"type"` // helm, compose or ansible
	TargetID     string       `json:"targetId"`
	Repo         string       `json:"repo"`
	SHA          string       `json:"sha,omitempty"`
	Images       []string     `json:"images,omitempty"` // the artifact's image references, pinned by digest
	Helm         *HelmSpec    `json:"helm,omitempty"`
	Compose      *ComposeSpec `json:"compose,omitempty"`
	Ansible      *AnsibleSpec `json:"ansible,omitempty"`
}

type HelmSpec struct {
	Namespace string            `json:"namespace"`
	Release   string            `json:"release"`
	Preview   bool              `json:"preview,omitempty"` // create the namespace with Labels, delete it on teardown
	Labels    map[string]string `json:"labels,omitempty"`
	Chart     string            `json:"chart,omitempty"`
	Version   string            `json:"version,omitempty"`
	Values    map[string]any    `json:"values,omitempty"` // repo values merged with inline target values
	Set       map[string]any    `json:"set,omitempty"`    // rendered helm.set, merged last
	Timeout   string            `json:"timeout,omitempty"`
}

type ComposeSpec struct {
	Host        string            `json:"host,omitempty"` // push targets only
	Dir         string            `json:"dir"`
	ComposeFile string            `json:"composeFile"` // file content
	Env         map[string]string `json:"env"`         // written to .cd.env
}

type AnsibleSpec struct {
	RepoURL   string         `json:"repoUrl"` // git URL to clone
	Ref       string         `json:"ref"`     // branch, tag or SHA
	Playbook  string         `json:"playbook"`
	Inventory string         `json:"inventory"`
	ExtraVars map[string]any `json:"extraVars"`
}
