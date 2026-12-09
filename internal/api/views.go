package api

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/Mtze/simple-cd/internal/agentapi"
	"github.com/Mtze/simple-cd/internal/config"
	"github.com/Mtze/simple-cd/internal/core"
	"github.com/Mtze/simple-cd/internal/store"
)

type targetView struct {
	ID                  string             `json:"id"`
	Project             string             `json:"project"`
	Type                string             `json:"type"`
	Preview             bool               `json:"preview"`
	Lockable            bool               `json:"lockable"`
	LockDurationSeconds int64              `json:"lockDurationSeconds"`
	Role                string             `json:"role,omitempty"`
	URL                 string             `json:"url,omitempty"`
	AutoDeploy          *config.AutoDeploy `json:"autoDeploy,omitempty"`
	Status              string             `json:"status"`
	Maintenance         *maintenanceView   `json:"maintenance,omitempty"`
	Lock                *lockView          `json:"lock,omitempty"`
	Current             *deployedView      `json:"current,omitempty"`
	Active              []deploymentView   `json:"active"`
	Permissions         core.Permissions   `json:"permissions"`
	Agent               *agentView         `json:"agent,omitempty"` // only targets with a target agent
	State               []slotView         `json:"state,omitempty"`
	Access              core.Access        `json:"access"`
}

// agentView is the newest run of a target's agent.
type agentView struct {
	Online   bool             `json:"online"`
	LastSeen *time.Time       `json:"lastSeen,omitempty"`
	Version  string           `json:"version,omitempty"`
	Host     string           `json:"host,omitempty"`
	Ready    bool             `json:"ready"` // online and every check passed
	Checks   []agentapi.Check `json:"checks"`
}

// slotView is the install state of one slot with its drift.
type slotView struct {
	agentapi.Slot
	ReportedAt time.Time `json:"reportedAt"`
	Drift      []string  `json:"drift"`
}

type maintenanceView struct {
	Reason string     `json:"reason"`
	By     string     `json:"by"`
	Since  *time.Time `json:"since,omitempty"`
}

type lockView struct {
	Holder string    `json:"holder"`
	Until  time.Time `json:"until"`
}

type deployedView struct {
	DeploymentID int64      `json:"deploymentId"`
	ArtifactID   *int64     `json:"artifactId,omitempty"`
	SHA          string     `json:"sha,omitempty"`
	RefName      string     `json:"refName,omitempty"`
	Source       string     `json:"source,omitempty"`
	PR           *int       `json:"pr,omitempty"`
	PRTitle      string     `json:"prTitle,omitempty"`
	Actor        string     `json:"actor"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
}

type artifactBrief struct {
	ID      int64  `json:"id"`
	Repo    string `json:"repo"`
	SHA     string `json:"sha"`
	Source  string `json:"source"`
	RefName string `json:"refName"`
	PR      *int   `json:"pr,omitempty"`
	PRTitle string `json:"prTitle,omitempty"`
	PRURL   string `json:"prUrl,omitempty"`
}

type deploymentView struct {
	*store.Deployment
	Artifact *artifactBrief `json:"artifact,omitempty"`
}

type artifactView struct {
	artifactBrief
	PRClosed        bool                `json:"prClosed"`
	RunURL          string              `json:"runUrl"`
	Workflow        string              `json:"workflow"`
	TriggeringActor string              `json:"triggeringActor"`
	OtherWorkflows  bool                `json:"otherWorkflows"`
	Images          []imageView         `json:"images"`
	HelmVersion     string              `json:"helmVersion,omitempty"`
	AutoDeploy      []string            `json:"autoDeploy"`
	CreatedAt       time.Time           `json:"createdAt"`
	Readiness       map[string][]string `json:"readiness"`
	DeployedTo      []string            `json:"deployedTo"`
}

type imageView struct {
	Name string `json:"name"`
	Ref  string `json:"ref"`
}

type previewView struct {
	*store.Preview
	Orphaned    bool   `json:"orphaned"`
	CanTeardown bool   `json:"canTeardown"`
	URL         string `json:"url,omitempty"`
}

func brief(a *store.Artifact) *artifactBrief {
	if a == nil {
		return nil
	}
	b := &artifactBrief{ID: a.ID, Repo: a.Repo, SHA: a.SHA, Source: a.Source, RefName: a.RefName, PR: a.PR, PRTitle: a.PRTitle}
	// The run URL comes from GitHub, so it carries the right host, also for GitHub Enterprise.
	if base, _, ok := strings.Cut(a.RunURL, "/actions/runs/"); ok && a.PR != nil {
		b.PRURL = base + "/pull/" + strconv.Itoa(*a.PR)
	}
	return b
}

// snapshot is the state needed to render targets, loaded once per request.
type snapshot struct {
	cfg       *config.Config
	states    map[string]store.TargetState
	active    map[string][]*store.Deployment
	current   map[string]*store.Deployment
	artifacts map[int64]*store.Artifact
	now       time.Time
	runs      map[string][]store.AgentRun // newest first
	slots     map[string][]store.TargetSlotState
}

func (s *Server) loadSnapshot(ctx context.Context) (*snapshot, error) {
	snap := &snapshot{cfg: s.Config.Get(), active: map[string][]*store.Deployment{}, artifacts: map[int64]*store.Artifact{}, now: time.Now()}
	var err error
	if snap.states, err = s.Store.TargetStates(ctx); err != nil {
		return nil, err
	}
	if snap.current, err = s.Store.CurrentDeployments(ctx); err != nil {
		return nil, err
	}
	active, err := s.Store.AllActive(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range active {
		snap.active[d.TargetID] = append(snap.active[d.TargetID], d)
	}
	runs, err := s.Store.AgentRuns(ctx, "")
	if err != nil {
		return nil, err
	}
	snap.runs = map[string][]store.AgentRun{}
	for _, r := range runs {
		snap.runs[r.Target] = append(snap.runs[r.Target], r)
	}
	slots, err := s.Store.AgentState(ctx, "")
	if err != nil {
		return nil, err
	}
	snap.slots = map[string][]store.TargetSlotState{}
	for _, sl := range slots {
		snap.slots[sl.Target] = append(snap.slots[sl.Target], sl)
	}
	return snap, nil
}

func (snap *snapshot) artifact(ctx context.Context, st *store.Store, id *int64) *store.Artifact {
	if id == nil {
		return nil
	}
	if a, ok := snap.artifacts[*id]; ok {
		return a
	}
	a, _ := st.Artifact(ctx, *id)
	snap.artifacts[*id] = a
	return a
}

func (s *Server) deploymentView(ctx context.Context, snap *snapshot, d *store.Deployment) deploymentView {
	return deploymentView{Deployment: d, Artifact: brief(snap.artifact(ctx, s.Store, d.ArtifactID))}
}

func (s *Server) targetView(ctx context.Context, snap *snapshot, u core.User, t config.Target) targetView {
	st := snap.states[t.ID]
	v := targetView{
		ID: t.ID, Project: t.Project, Type: t.Type, Preview: t.Preview, Lockable: t.Lockable,
		LockDurationSeconds: int64(snap.cfg.LockDuration(t).Seconds()), Role: t.Role, AutoDeploy: t.AutoDeploy,
		Status:      core.TargetStatus(t, st, snap.active[t.ID], snap.now),
		URL:         targetURL(t),
		Permissions: core.PermissionsFor(u, t), Access: core.AccessFor(t), Active: []deploymentView{},
	}
	if st.Maintenance {
		v.Maintenance = &maintenanceView{Reason: st.MaintenanceReason, By: st.MaintenanceBy, Since: st.MaintenanceSince}
	}
	if t.Lockable && st.Locked(snap.now) {
		v.Lock = &lockView{Holder: st.LockHolder, Until: *st.LockUntil}
	}
	for _, d := range snap.active[t.ID] {
		v.Active = append(v.Active, s.deploymentView(ctx, snap, d))
	}
	if d := snap.current[t.ID]; d != nil && !t.Preview {
		cur := &deployedView{DeploymentID: d.ID, ArtifactID: d.ArtifactID, Actor: d.Actor, FinishedAt: d.FinishedAt}
		if a := snap.artifact(ctx, s.Store, d.ArtifactID); a != nil {
			cur.SHA, cur.RefName, cur.Source, cur.PR, cur.PRTitle = a.SHA, a.RefName, a.Source, a.PR, a.PRTitle
		}
		v.Current = cur
	}
	if t.Agent {
		v.Agent = agentOf(snap.runs[t.ID])
		for _, sl := range snap.slots[t.ID] {
			v.State = append(v.State, s.slotView(ctx, snap, t, sl))
		}
	}
	return v
}

func agentOf(runs []store.AgentRun) *agentView {
	v := &agentView{Checks: []agentapi.Check{}}
	if len(runs) == 0 {
		return v
	}
	r := runs[0]
	v.LastSeen, v.Version, v.Host = &r.LastSeen, r.Version, r.Host
	v.Online = r.Now.Sub(r.LastSeen) < agentapi.OnlineWindow
	json.Unmarshal(r.Checks, &v.Checks)
	v.Ready = v.Online && len(v.Checks) > 0
	for _, c := range v.Checks {
		v.Ready = v.Ready && c.OK
	}
	return v
}

func (s *Server) slotView(ctx context.Context, snap *snapshot, t config.Target, sl store.TargetSlotState) slotView {
	v := slotView{ReportedAt: sl.ReportedAt, Drift: []string{}}
	json.Unmarshal(sl.Report, &v.Slot)
	last := snap.current[t.ID]
	if t.Preview || last == nil || last.Slot != sl.Slot {
		last, _ = s.Store.LastSucceeded(ctx, t.ID, sl.Slot)
	}
	var a *store.Artifact
	if last != nil {
		a = snap.artifact(ctx, s.Store, last.ArtifactID)
	}
	if d := core.Drift(last, a, v.Slot); d != nil {
		v.Drift = d
	}
	return v
}

func (s *Server) artifactView(snap *snapshot, a *store.Artifact) artifactView {
	v := artifactView{
		artifactBrief: *brief(a), PRClosed: a.PRClosed, RunURL: a.RunURL, Workflow: a.Workflow,
		TriggeringActor: a.TriggeringActor, OtherWorkflows: a.OtherWorkflows, Images: []imageView{},
		AutoDeploy: a.Manifest.AutoDeploy, CreatedAt: a.CreatedAt, Readiness: map[string][]string{}, DeployedTo: []string{},
	}
	if v.AutoDeploy == nil {
		v.AutoDeploy = []string{}
	}
	for _, img := range a.Manifest.Images {
		v.Images = append(v.Images, imageView(img))
	}
	if a.Manifest.Helm != nil {
		v.HelmVersion = a.Manifest.Helm.Version
	}
	for _, t := range snap.cfg.TargetsOf(a.Repo) {
		r := core.Readiness(snap.cfg, t, a)
		if r == nil {
			r = []string{}
		}
		v.Readiness[t.ID] = r
		if d := snap.current[t.ID]; d != nil && d.ArtifactID != nil && *d.ArtifactID == a.ID {
			v.DeployedTo = append(v.DeployedTo, t.ID)
		}
	}
	return v
}

func (s *Server) previewView(cfg *config.Config, u core.User, p *store.Preview) previewView {
	t, known := cfg.Target(p.TargetID)
	can := u.IsAdmin() || (known && core.PermissionsFor(u, t).Deploy)
	v := previewView{Preview: p, Orphaned: !known, CanTeardown: can && p.Status == store.PreviewActive}
	if known && p.Status == store.PreviewActive {
		v.URL = t.PreviewURL(p.PR)
	}
	return v
}

// targetURL hides the url template of preview targets; each preview has its own.
func targetURL(t config.Target) string {
	if t.Preview {
		return ""
	}
	return t.URL
}

func projectRole(u core.User, project string) string {
	if u.IsAdmin() {
		return core.RoleMaintainer
	}
	return u.ProjectRole(project)
}

func sameProject(a, b string) bool { return strings.EqualFold(a, b) }
