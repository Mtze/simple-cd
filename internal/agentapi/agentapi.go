// Package agentapi holds the types that the server and a target agent
// exchange under /agent/v1/ (docs/reference/agent-protocol.md).
//
// The agent holds one Server-Sent Events stream (GET /agent/v1/stream) and
// sends everything else as JSON POSTs. Every request carries a Vault identity
// token of the agent as bearer token; its claim simple_cd_target names the
// target.
package agentapi

import (
	"time"

	"github.com/Mtze/simple-cd/internal/executor"
)

// Path is the prefix of every agent route. The protocol version is part of it.
const Path = "/agent/v1"

// Audience is the audience of the agent's identity tokens; TargetClaim the
// claim that carries the target id.
const (
	Audience    = "simple-cd-server"
	TargetClaim = "simple_cd_target"
)

// Timing shared by both sides.
const (
	PingInterval   = 15 * time.Second // server pings every stream this often
	AckWindow      = 15 * time.Second // a claim must be acked within this time
	ReportInterval = 60 * time.Second // agent reports at least this often
	OnlineWindow   = 30 * time.Second // an agent seen within this time is online
)

// Limits the server enforces.
const (
	MaxReportBytes = 256 << 10
	MaxChunkBytes  = 256 << 10
	MaxLogBytes    = 2 << 20
)

// Events on the stream. The event name is the SSE "event:" field, the data
// one JSON object.
const (
	EventTarget = "target"
	EventJob    = "job"
	EventCancel = "cancel"
	EventPing   = "ping"
)

// Target tells the agent what the configuration says about its target. It
// comes at connect and whenever the configuration changes. Configured is
// false while the target is missing from the configuration; the agent then
// gets no jobs.
type Target struct {
	ID         string `json:"id"`
	Configured bool   `json:"configured"`
	Type       string `json:"type,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
	Dir        string `json:"dir,omitempty"`
	Preview    bool   `json:"preview,omitempty"`
}

// Job hands a claimed job to the agent. The agent acks it before it starts.
type Job struct {
	ID         int64         `json:"id"`
	Claim      string        `json:"claim"`
	Spec       executor.Spec `json:"spec"`
	Deadline   time.Time     `json:"deadline"`
	MinVersion string        `json:"minVersion,omitempty"`
}

// Cancel stops a running job.
type Cancel struct {
	ID int64 `json:"id"`
}

// Ping lists the jobs the server counts as active for this run. The agent
// stops every running job that is missing, which catches a cancel it missed
// while the stream was down.
type Ping struct {
	Jobs []int64 `json:"jobs"`
}

// Finish is the result of a job. Revision is the Helm revision after a
// successful deploy.
type Finish struct {
	Claim     string `json:"claim"`
	Succeeded bool   `json:"succeeded"`
	Message   string `json:"message"`
	Revision  int    `json:"revision,omitempty"`
}

// Ack takes a claimed job.
type Ack struct {
	Claim string `json:"claim"`
}

// Report is the capability report and the install state. It carries only
// these fields: never values, environment variables, labels or annotations.
type Report struct {
	Run    string  `json:"run"`
	Checks []Check `json:"checks"`
	State  []Slot  `json:"state"`
}

// Check is one capability check, such as "vault can read the target secret".
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Slot is the install state of one slot: the target, or one preview namespace.
type Slot struct {
	Slot      string     `json:"slot"` // "" or the PR number
	Release   *Release   `json:"release,omitempty"`
	Workloads []Workload `json:"workloads,omitempty"`
	Error     string     `json:"error,omitempty"`
}

// Release is a Helm release from helm history.
type Release struct {
	Status     string `json:"status"`
	Revision   int    `json:"revision"`
	Chart      string `json:"chart"`
	AppVersion string `json:"appVersion"`
	Updated    string `json:"updated"`
}

// Workload is a Deployment, StatefulSet or DaemonSet (Helm) or a Compose
// service, with its configured images.
type Workload struct {
	Kind     string   `json:"kind"` // Deployment, StatefulSet, DaemonSet or service
	Name     string   `json:"name"`
	Desired  int      `json:"desired"`
	Ready    int      `json:"ready"`
	State    string   `json:"state,omitempty"`  // Compose container state
	Health   string   `json:"health,omitempty"` // Compose health
	Restarts int      `json:"restarts,omitempty"`
	Images   []string `json:"images"`
}
