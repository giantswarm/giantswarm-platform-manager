// Package actions is the Action record: a namespaced custom resource in the
// manager's API group on the hub, one per enablement or reconcile a person
// commits — who asked for what on which installations, the pull requests,
// the approval, the rollout, the probes and the result. get_action and
// list_actions read it; commit creates it and moves its state. The chart
// ships the CRD.
package actions

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/plan"
)

// The API group and version of the Action, as the chart's CRD declares them.
const (
	Group    = "platform-manager.giantswarm.io"
	Version  = "v1alpha1"
	Kind     = "Action"
	Resource = "actions"
)

// GVR is the Action's group, version and resource.
var GVR = schema.GroupVersionResource{Group: Group, Version: Version, Resource: Resource}

// ErrNotFound is an Action name the hub does not have.
var ErrNotFound = errors.New("action not found")

// Action is the record as the tools answer it.
type Action struct {
	ResourceVersion string    `json:"-"`
	Name            string    `json:"name"`
	Namespace       string    `json:"namespace"`
	CreatedAt       time.Time `json:"createdAt"`
	Spec            Spec      `json:"spec"`
	Status          Status    `json:"status"`
}

// Spec is what was asked: by whom, on which installations, which capability,
// with which inputs. Written once by commit.
type Spec struct {
	Actor      Actor  `json:"actor"`
	Capability string `json:"capability"`
	// CapabilityByInstallation names the definition that rendered an
	// installation of the wave where it is not Capability: the hub on the
	// agent platform whose shared values a cluster-mcp-servers wave draws
	// with its targets, or the reverse.
	CapabilityByInstallation map[string]string `json:"capabilityByInstallation,omitempty"`
	Installations            []string          `json:"installations"`
	Inputs                   map[string]any    `json:"inputs,omitempty"`
	// InputsByInstallation are the inputs each installation was rendered
	// from at commit — the typed inputs over the facts on record — so a
	// verify that has no GitHub token to re-read the facts (the live
	// registration) renders the same document. Keyed by installation.
	InputsByInstallation map[string]map[string]any `json:"inputsByInstallation,omitempty"`
	// DeferredPairs names the generated pairs omitted from each installation's
	// commit render and its rollout verification.
	DeferredPairs map[string][]string `json:"deferredPairs,omitempty"`
	// GeneratedByInstallation names the generated values each installation's
	// commit render holds, without the deferred pairs: the pairs its rollout
	// verification probes. Names only, never a value.
	GeneratedByInstallation map[string][]string `json:"generatedByInstallation,omitempty"`
	// Kind is "enable", "reconcile" or "disable".
	Kind string `json:"kind"`
	// Customer marks a customer installation among the targets: the Account
	// Engineers' channel is told once its change is applied.
	Customer bool `json:"customer,omitempty"`
	// AccountEngineers names, for the customer installations among the
	// targets, the account engineer the installations catalog records for
	// each (giantswarm.io/account-engineer) — in the installations' order,
	// without repeats, "none on record for <installation>" where the catalog
	// names none — so the review and the notice say whose customer is touched.
	AccountEngineers []string `json:"accountEngineers,omitempty"`
	// AccountEngineerOf maps each customer installation among the targets to
	// its account engineer as AccountEngineers words it: the notice to the
	// Account Engineers' channel once that installation's change is applied
	// names them.
	AccountEngineerOf map[string]string `json:"accountEngineerOf,omitempty"`
	// Reason is why the actor commits the change, in their words: required on
	// a commit, the review's and the notices' "why".
	Reason string `json:"reason,omitempty"`
	// Changes is, per installation, what the commit changes as a person
	// reads it (plan.Summary): one line per component — new, versions,
	// values keys, rotated credentials. Names and versions, never a secret value.
	Changes map[string][]string `json:"changes,omitempty"`
	// Change is the plan's change in one clause — files by change, generated
	// secrets by name — on the record and in the pull requests; never a value.
	Change string `json:"change,omitempty"`
	// Rotate names the generated values the person asked to rotate
	// (reconcile_capability's rotate), sorted: the review names them apart
	// from the rotations a file to write forced. Names only.
	Rotate []string `json:"rotate,omitempty"`
	// Markers are, per installation, the file whose presence on the default
	// branch of its repository means the capability's fileset is on record
	// — the definition's enabled marker, resolved to the installation's
	// repository as "owner/repo:path" — what the resync reads to see the
	// fileset gone again (a revert). Recorded at commit.
	Markers map[string]string `json:"markers,omitempty"`
	// KeptByInstallation holds the audience identifiers and trusted-issuer
	// digests of each installation's merged values for live verification.
	// Recorded at commit; identifiers and hashes only.
	KeptByInstallation map[string][]plan.Kept `json:"keptByInstallation,omitempty"`
	// Skipped are the installations of the set a wave left out, and why:
	// never a target, no pull request.
	Skipped []Skipped `json:"skipped,omitempty"`
	// Governance is, per installation, the platform's governance the commit
	// changes (plan.GovernanceOf), old → new with what loosens: such an
	// action is approved by a second person, on test installations too, and
	// its approval and merge are audited. Recorded at commit.
	Governance map[string]plan.GovernanceChange `json:"governance,omitempty"`
	// GovernanceAfter is, per installation, the governance the commit leaves
	// on record (plan.GovernanceSnapshot as JSON; a disable's is the
	// governance before it): what merge_action writes to the installation's
	// reviewed-governance record (GovernanceRecord) once the team approved a
	// governance change of the action. Values only.
	GovernanceAfter map[string]string `json:"governanceAfter,omitempty"`
	// GovernanceBase is, per installation, the reviewed-governance record the
	// plan compared with (RecordIdentity, "none" for none): merge_action
	// merges a stage of an approved governance change, and writes the record,
	// only while the installation's record is still that one.
	GovernanceBase map[string]string `json:"governanceBase,omitempty"`
}

// Skipped is an installation of a wave's set that is not a target.
type Skipped struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// Actor is the person the action ran as.
type Actor struct {
	Login string `json:"login"`
	ID    int64  `json:"id,omitempty"`
	Email string `json:"email,omitempty"`
}

// Status is how the action went, under the status subresource.
type Status struct {
	Commit *CommitStatus `json:"commit,omitempty"`
	// State is one of the installations' states an action produces —
	// pending approval, ready to merge, rolling out, waiting for the
	// customer, enabled, drifted, failed — or one of the action's own: refused, denied,
	// reverted, withdrawn, removed.
	State        string        `json:"state,omitempty"`
	PullRequests []PullRequest `json:"pullRequests,omitempty"`
	// Rotated names the generated values the commit drew anew over a value
	// on record: a new file needed a value frozen in an existing encrypted
	// file, so every file of the name got the new one. Names only.
	Rotated  []string  `json:"rotated,omitempty"`
	Approval *Approval `json:"approval,omitempty"`
	Rollout  *Rollout  `json:"rollout,omitempty"`
	Probes   []Probe   `json:"probes,omitempty"`
	Result   *Result   `json:"result,omitempty"`
	// KeptByInstallation holds snapshots read from committed values when spec
	// carries none. Only identifiers and digests are stored.
	KeptByInstallation map[string][]plan.Kept `json:"keptByInstallation,omitempty"`
	// SyncedAt and SyncedBy say when the record last followed GitHub — the
	// pull requests read, the markers of the merged stages read — and as
	// whom: the resync runs with the token of the person reading the
	// record, never with one of the manager's.
	SyncedAt *time.Time `json:"syncedAt,omitempty"`
	SyncedBy string     `json:"syncedBy,omitempty"`
	// Orphans are, where the definition's Kustomization does not prune, the
	// objects that stay on the installations until a person deletes them:
	// on a disable, its checklist; on an enable or a reconcile, the
	// checklist of what its plan takes off the record, recorded at commit;
	// on a removed action, every object the definition rendered. Read from
	// the record and the render of the inputs on record, never from the
	// cluster.
	Orphans []Orphan `json:"orphans,omitempty"`
	// Withdrawal is the actor's word on a merged action that failed or was
	// reverted: who withdrew it, why and when (deny_action on a merged
	// action). The review's thread carries the same.
	Withdrawal *Withdrawal `json:"withdrawal,omitempty"`
	// Governance is, per installation, a governance change found after the
	// commit recorded the Action: the values on the default branch moved
	// between the plan and the pull requests, which write over what was
	// merged meanwhile. It counts as spec.governance does (GovernanceOf).
	Governance map[string]plan.GovernanceChange `json:"governance,omitempty"`
}

// CommitStatus fences approval until creation finishes and retains uncertain remote writes.
type CommitStatus struct {
	Complete bool                `json:"complete"`
	Pending  []PullRequestIntent `json:"pending,omitempty"`
}

// PullRequestIntent identifies a remote write before its result is known.
type PullRequestIntent struct {
	Installation string `json:"installation"`
	Repository   string `json:"repository"`
	Head         string `json:"head"`
}

// Withdrawal is the actor withdrawing a merged action, with the reason.
type Withdrawal struct {
	By     string     `json:"by"`
	Reason string     `json:"reason"`
	At     *time.Time `json:"at,omitempty"`
}

// Orphan is one object a change left behind on an installation: the fleet's
// Kustomization over the tree does not prune, so the HelmRelease, the
// Secrets and what else the files carried stay after they are off the
// record — by a revert, a disable, or a reconcile that removes them.
type Orphan struct {
	Installation string `json:"installation"`
	Kind         string `json:"kind"`
	Namespace    string `json:"namespace,omitempty"`
	Name         string `json:"name"`
	// Takes is what deleting the object takes with it, on a checklist.
	Takes string `json:"takes,omitempty"`
	// Stage is the installation of the action whose commit recorded the
	// object on a checklist; Installation is the one it is on, another where
	// the stage's plan took it out of that installation's tree. Repository
	// is the repository whose pull request of the stage takes it off the
	// record: once that pull request is merged, the object stays on the
	// cluster whatever the stage's other pull requests are.
	Stage      string `json:"stage,omitempty"`
	Repository string `json:"repository,omitempty"`
}

// PullRequest is one PR the action opened.
type PullRequest struct {
	// Installation is the wave's stage the pull request belongs to.
	Installation string `json:"installation,omitempty"`
	Repository   string `json:"repository"`
	Number       int    `json:"number"`
	URL          string `json:"url,omitempty"`
	State        string `json:"state,omitempty"`
	// Head and HeadSHA are the branch and the commit the pull request was
	// opened with; the merge refuses a head that moved since.
	Head    string `json:"head,omitempty"`
	HeadSHA string `json:"headSha,omitempty"`
	// MergeCommit, MergedAt and MergedBy are the merge as GitHub records
	// it: the commit on the base branch, when, and the login that merged —
	// the actor through merge_action, or whoever merged the pull request
	// outside the manager, read by the resync. ClosedAt is when a pull
	// request was closed unmerged.
	MergeCommit string     `json:"mergeCommit,omitempty"`
	MergedAt    *time.Time `json:"mergedAt,omitempty"`
	MergedBy    string     `json:"mergedBy,omitempty"`
	ClosedAt    *time.Time `json:"closedAt,omitempty"`
	// Revert is the commit on the default branch that brought every file the
	// merge changed back to its content before the merge, as the watch or the
	// withdrawal read it: the pull request is reverted.
	Revert *Revert `json:"revert,omitempty"`
}

// Revert is the commit that took a merged pull request back: its SHA and
// page, the pull request it came through when GitHub links one, and when the
// manager read it.
type Revert struct {
	Commit         string     `json:"commit"`
	URL            string     `json:"url,omitempty"`
	PullRequest    int        `json:"pullRequest,omitempty"`
	PullRequestURL string     `json:"pullRequestUrl,omitempty"`
	At             *time.Time `json:"at,omitempty"`
}

// Approval is the team review the action asked for and its decision.
type Approval struct {
	Channel       string     `json:"channel,omitempty"`
	ReviewID      string     `json:"reviewId,omitempty"`
	NoticeChannel string     `json:"noticeChannel,omitempty"`
	PostedAt      *time.Time `json:"postedAt,omitempty"`
	Decision      string     `json:"decision,omitempty"`
	DecidedBy     string     `json:"decidedBy,omitempty"`
	Reason        string     `json:"reason,omitempty"`
	At            *time.Time `json:"at,omitempty"`
}

// Rollout is the wave over the installations, in order.
type Rollout struct {
	StartedAt     *time.Time            `json:"startedAt,omitempty"`
	FinishedAt    *time.Time            `json:"finishedAt,omitempty"`
	Installations []InstallationRollout `json:"installations,omitempty"`
}

// InstallationRollout is one installation's place in the wave, with the
// picture the last watch read of it.
type InstallationRollout struct {
	Name    string `json:"name"`
	State   string `json:"state,omitempty"`
	Message string `json:"message,omitempty"`
	// Objects are the Flux objects the render names on the installation as
	// the last watch read them, each with its Ready condition and revision.
	Objects []RolloutObject `json:"objects,omitempty"`
	// WatchedAt and WatchedBy say when the last watch read the installation
	// and as whom; ReportedAt when the stage's report reached the review's
	// thread (cleared when the state moves on).
	WatchedAt  *time.Time `json:"watchedAt,omitempty"`
	WatchedBy  string     `json:"watchedBy,omitempty"`
	ReportedAt *time.Time `json:"reportedAt,omitempty"`
	// NoticedAt is when the Account Engineers' channel was told the change is
	// applied on this customer installation: once, at its first enabled.
	NoticedAt *time.Time `json:"noticedAt,omitempty"`
	// Baselines are the Helm releases that ran at the stage's merges, as
	// merge_action read them right before the merge, as the resync that
	// started a stage merged outside merge_action read them in a release
	// history, or as the watch first read them there: what the watch proves a
	// release with the merged values against once Flux's history no longer
	// keeps them.
	Baselines []ReleaseBaseline `json:"baselines,omitempty"`
	// ValuesSeen are, for a merge whose release that ran at it is on record
	// nowhere, when a watch first read the values the HelmRelease reads as
	// the merged ones: a release deployed well after that was made from
	// them, which proves the merge without the release that ran at it.
	ValuesSeen []ValuesSeen `json:"valuesSeen,omitempty"`
	// FluxChecks are, per HelmRelease, helm-controller's last finished check
	// a watch read, with the versions of the values sources around that read:
	// a later finished check, found with the same versions, started after it
	// and composed the values those sources hold.
	FluxChecks []FluxCheckSeen `json:"fluxChecks,omitempty"`
}

// FluxCheckSeen is helm-controller's last finished check of a HelmRelease
// (Release, as "namespace/name") as a watch read it: when helm-controller
// wrote the status at its end (Written, its managed-fields time), the
// HelmRelease's generation, the digest of its status but the composed
// values' digest (Status) and the resourceVersions of its valuesFrom sources
// (Sources), as verify.FluxCheck holds them.
type FluxCheckSeen struct {
	Release    string `json:"release"`
	Sources    string `json:"sources"`
	Generation int64  `json:"generation"`
	Status     string `json:"status"`
	Written    string `json:"written"`
}

// ValuesSeen is when a watch first read the values a HelmRelease (Release,
// as "namespace/name") reads as the ones a pull request (PullRequest, as
// "owner/repo#n") merged.
type ValuesSeen struct {
	Release     string    `json:"release"`
	PullRequest string    `json:"pullRequest"`
	At          time.Time `json:"at"`
}

// ReleaseBaseline is the Helm release a HelmRelease (Release, as
// "namespace/name") ran when a pull request (PullRequest, as "owner/repo#n")
// was merged: its version, when it was deployed and the digest of its values
// (helm-controller's configDigest). Version 0, with no digest, says no
// release ran at the merge: merge_action found no HelmRelease right before
// it, or the HelmRelease was created after it and installed its first
// release after it.
type ReleaseBaseline struct {
	Release      string     `json:"release"`
	PullRequest  string     `json:"pullRequest"`
	Version      int        `json:"version"`
	ConfigDigest string     `json:"configDigest"`
	Deployed     *time.Time `json:"deployed,omitempty"`
}

// RolloutObject is one Flux object of the rollout as the watch read it:
// Ready is the condition's status (True, False, Unknown; "" when the object
// could not be read, Message saying why), Revision what the object reports
// as applied or attempted.
type RolloutObject struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Ready     string `json:"ready,omitempty"`
	Revision  string `json:"revision,omitempty"`
	Message   string `json:"message,omitempty"`
}

// Probe is one probe's outcome on one installation.
type Probe struct {
	ID           string     `json:"id"`
	Installation string     `json:"installation,omitempty"`
	Result       string     `json:"result,omitempty"`
	Message      string     `json:"message,omitempty"`
	At           *time.Time `json:"at,omitempty"`
}

// Result is the action's final word.
type Result struct {
	State   string     `json:"state"`
	Message string     `json:"message,omitempty"`
	At      *time.Time `json:"at,omitempty"`
}

// Filter narrows list_actions.
type Filter struct {
	Installation string
	Capability   string
}

// Reader reads Actions on the hub.
type Reader interface {
	Get(ctx context.Context, name string) (*Action, error)
	// List answers every Action matching f, newest first.
	List(ctx context.Context, f Filter) ([]Action, error)
	// Namespace is where the Actions live.
	Namespace() string
}

// Client reads Actions through the dynamic client, as the manager's own
// ServiceAccount: the record is the manager's, not the person's.
type Client struct {
	c  dynamic.Interface
	ns string
}

// InCluster builds the reader from the pod's ServiceAccount, for namespace.
func InCluster(namespace string) (*Client, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("actions: in-cluster config: %w", err)
	}
	c, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("actions: client: %w", err)
	}
	return New(c, namespace), nil
}

// New builds the reader over c for namespace (the fake in tests).
func New(c dynamic.Interface, namespace string) *Client { return &Client{c: c, ns: namespace} }

// Namespace is where the Actions live.
func (c *Client) Namespace() string { return c.ns }

// Get reads one Action by name.
func (c *Client) Get(ctx context.Context, name string) (*Action, error) {
	u, err := c.c.Resource(GVR).Namespace(c.ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %s/%s", ErrNotFound, c.ns, name)
		}
		return nil, fmt.Errorf("actions: get %s/%s: %w", c.ns, name, err)
	}
	return fromUnstructured(u)
}

// List answers every Action matching f, newest first.
func (c *Client) List(ctx context.Context, f Filter) ([]Action, error) {
	list, err := c.c.Resource(GVR).Namespace(c.ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("actions: list in %s: %w", c.ns, err)
	}
	out := make([]Action, 0, len(list.Items))
	for i := range list.Items {
		a, err := fromUnstructured(&list.Items[i])
		if err != nil {
			return nil, err
		}
		if f.matches(*a) {
			out = append(out, *a)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// matches compares f.Capability with the definition that rendered
// f.Installation's stage, or with any definition of a when f names no
// installation.
func (f Filter) matches(a Action) bool {
	switch {
	case f.Installation != "" && !a.Includes(f.Installation):
		return false
	case f.Capability == "":
		return true
	case f.Installation != "":
		return a.CapabilityOf(f.Installation) == f.Capability
	}
	return a.Spec.Capability == f.Capability || slices.Contains(slices.Collect(maps.Values(a.Spec.CapabilityByInstallation)), f.Capability)
}

func fromUnstructured(u *unstructured.Unstructured) (*Action, error) {
	var body struct {
		Spec   Spec   `json:"spec"`
		Status Status `json:"status"`
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &body); err != nil {
		return nil, fmt.Errorf("actions: %s/%s: %w", u.GetNamespace(), u.GetName(), err)
	}
	ReadyToMerge(&body.Status)
	return &Action{ResourceVersion: u.GetResourceVersion(), Name: u.GetName(), Namespace: u.GetNamespace(), CreatedAt: u.GetCreationTimestamp().Time, Spec: body.Spec, Status: body.Status}, nil
}

// ReadyToMerge moves a status pending approval whose approval is not
// required — every target a test installation — to ready to merge, and its
// stages pending approval with it: nobody approves it, its actor merges it.
// A record from before the state of its own reads the same.
func ReadyToMerge(s *Status) {
	if s.Approval == nil || s.Approval.Decision != DecisionNotRequired {
		return
	}
	if s.State == StatePendingApproval {
		s.State = StateReadyToMerge
	}
	if s.Rollout != nil {
		for i := range s.Rollout.Installations {
			if s.Rollout.Installations[i].State == StatePendingApproval {
				s.Rollout.Installations[i].State = StateReadyToMerge
			}
		}
	}
}

// Unstructured renders a as the resource the API server stores — the shape
// commit writes and the tests seed.
func Unstructured(a Action) *unstructured.Unstructured {
	spec, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&a.Spec)
	status, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&a.Status)
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": Group + "/" + Version, "kind": Kind,
		"metadata": map[string]any{"name": a.Name, "namespace": a.Namespace, "creationTimestamp": a.CreatedAt.UTC().Format(time.RFC3339)},
		"spec":     spec, "status": status,
	}}
	u.SetResourceVersion(a.ResourceVersion)
	return u
}

// Includes says whether the action names installation.
func (a Action) Includes(installation string) bool {
	return slices.Contains(a.Spec.Installations, installation)
}

// CapabilityOf is the definition that rendered installation's stage.
func (a Action) CapabilityOf(installation string) string {
	if c, ok := a.Spec.CapabilityByInstallation[installation]; ok {
		return c
	}
	return a.Spec.Capability
}

// KeptOnRecord holds installation's audience identifiers and issuer digests,
// including snapshots of committed values recorded by the rollout watch.
func (a Action) KeptOnRecord(installation string) []plan.Kept {
	kept := a.Spec.KeptByInstallation[installation]
	if snapshot := a.Status.KeptByInstallation[installation]; len(snapshot) > 0 {
		return append(slices.Clone(kept), snapshot...)
	}
	return kept
}

// InputsOnRecord are the inputs installation was rendered from, as the
// record carries them: its entry of InputsByInstallation, else the action's
// inputs when they are a single installation's merged document (the shape
// commit records for one installation), else nil.
func (a Action) InputsOnRecord(installation string) map[string]any {
	if in, ok := a.Spec.InputsByInstallation[installation]; ok {
		return in
	}
	if facts, ok := a.Spec.Inputs["installation"].(map[string]any); ok {
		if name, _ := facts["name"].(string); name == installation {
			return a.Spec.Inputs
		}
	}
	return nil
}

// The states an Action carries in status.state. pending approval, ready to
// merge, rolling out, waiting for the customer, enabled, drifted and failed are the
// installations' states an action produces (installations.State); refused,
// denied, reverted, withdrawn and removed are the action's own — the gate
// refused it before any write, the installation unreadable as the person or
// without repositories on record; a member withdrew it before its merge; a
// merged pull request of it was reverted on the default branch; its actor
// withdrew it after the merge; or the fileset it wrote left the
// repositories' default branch again — and the installation's state read
// from its repositories stands.
const (
	StatePendingApproval    = string(installations.StatePendingApproval)
	StateReadyToMerge       = string(installations.StateReadyToMerge)
	StateFailed             = string(installations.StateFailed)
	StateRefused            = "refused"
	StateRollingOut         = string(installations.StateRollingOut)
	StateWaitingForCustomer = string(installations.StateWaitingForCustomer)
	StateEnabled            = string(installations.StateEnabled)
	StateDrifted            = string(installations.StateDrifted)
	StateDenied             = "denied"
	StateReverted           = "reverted"
	StateWithdrawn          = "withdrawn"
	StateRemoved            = "removed"
	// StateDisabled is a disable's own end: every pull request merged and the
	// definition's marker gone from the default branch.
	StateDisabled = "disabled"
)

// Terminal says whether state is one no read moves the action out of:
// refused and denied never wrote to the repositories, withdrawn is the
// actor's last word on a merged action, removed the revert's. A failed
// action is not terminal for the resync — a stage that failed after its
// merge can still be reverted — and neither is a reverted one: the actor
// withdraws it, and its fileset gone whole removes it.
func Terminal(state string) bool {
	return state == StateRefused || state == StateDenied || state == StateWithdrawn || state == StateRemoved || state == StateDisabled
}

// Settled says whether state is one no stage's read moves the action out
// of: a terminal one, or reverted — the watch and the live verify leave it
// for its actor's withdrawal.
func Settled(state string) bool {
	return Terminal(state) || state == StateReverted
}

// InstallationState is the state the action gives installation: its stage of
// the rollout when the rollout has one, else the action's state. A stage the
// wave never reached answers "" — the state read from the files stands.
func (a Action) InstallationState(installation string) string {
	if a.Status.Rollout != nil {
		for _, r := range a.Status.Rollout.Installations {
			if r.Name == installation {
				return r.State
			}
		}
	}
	return a.Status.State
}

// StagePullRequests are the pull requests of one stage of the wave; a pull
// request recorded without a stage belongs to the action's first installation.
func (a Action) StagePullRequests(installation string) []int {
	var idx []int
	for i, pr := range a.Status.PullRequests {
		stage := pr.Installation
		if stage == "" && len(a.Spec.Installations) > 0 {
			stage = a.Spec.Installations[0]
		}
		if stage == installation {
			idx = append(idx, i)
		}
	}
	return idx
}

// The kinds of an action, spec.kind.
const (
	KindEnable    = "enable"
	KindReconcile = "reconcile"
	// KindDisable removes a capability from one installation: its fileset
	// leaves the repositories, the objects the fleet's Kustomization does not
	// prune are the checklist recorded as Orphans.
	KindDisable = "disable"
)

// The states of a pull request the action opened: open until merged as the
// actor or closed by a denial.
const (
	PullRequestOpen   = "open"
	PullRequestMerged = "merged"
	PullRequestClosed = "closed"
)

// The decisions of an approval. DecisionMergedWithoutApproval is the
// resync's: every pull request of the action was merged outside merge_action
// before the team decided, and the record names who merged them.
// DecisionNotRequired is the commit's: every target is one of Giant Swarm's
// test installations, so no review is posted and the merge is told to the
// team's standup channel instead.
const (
	DecisionApproved              = "approved"
	DecisionDenied                = "denied"
	DecisionMergedWithoutApproval = "merged without approval"
	DecisionNotRequired           = "not required"
)

// Writer creates Actions and moves their status; commit writes with it, as
// the manager's own ServiceAccount.
type Writer interface {
	// Create stores a new Action; its name must be unique in the namespace.
	Create(ctx context.Context, a Action) (*Action, error)
	// UpdateStatus replaces the status only if the Action's resourceVersion still matches.
	UpdateStatus(ctx context.Context, a *Action, s Status) (*Action, error)
}

// Store reads and writes Actions: what the tools run with.
type Store interface {
	Reader
	Writer
}

// Create stores a new Action.
func (c *Client) Create(ctx context.Context, a Action) (*Action, error) {
	a.Namespace = c.ns
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now()
	}
	u, err := c.c.Resource(GVR).Namespace(c.ns).Create(ctx, Unstructured(a), metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("actions: create %s/%s: %w", c.ns, a.Name, err)
	}
	// The status subresource is written apart from the object: a Create
	// carries none, so the initial status follows in its own write.
	a.ResourceVersion = u.GetResourceVersion()
	return c.UpdateStatus(ctx, &a, a.Status)
}

// UpdateStatus replaces the status using the version that the caller read.
func (c *Client) UpdateStatus(ctx context.Context, a *Action, s Status) (*Action, error) {
	res := c.c.Resource(GVR).Namespace(c.ns)
	u := Unstructured(*a)
	status, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&s)
	if err != nil {
		return nil, fmt.Errorf("actions: encode status: %w", err)
	}
	u.Object["status"] = status
	u, err = res.UpdateStatus(ctx, u, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("actions: update status of %s/%s: %w", c.ns, a.Name, err)
	}
	return fromUnstructured(u)
}

// NewName is a fresh Action name: <kind>-<installation>-<six random
// lowercase alphanumerics>, a DNS label the API server accepts.
func NewName(kind, installation string) (string, error) {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return "", fmt.Errorf("actions: name: %w", err)
	}
	for i, b := range suffix {
		suffix[i] = alphabet[int(b)%len(alphabet)]
	}
	return kind + "-" + installation + "-" + string(suffix), nil
}

// GovernanceOf is, per installation, every governance change of a: what
// the commit recorded (spec.governance) and what was found after it
// (status.governance), the lines of both.
func GovernanceOf(a *Action) map[string]plan.GovernanceChange {
	if len(a.Status.Governance) == 0 {
		return a.Spec.Governance
	}
	out := map[string]plan.GovernanceChange{}
	for n, g := range a.Spec.Governance {
		out[n] = g
	}
	for n, g := range a.Status.Governance {
		have := out[n]
		have.Lines = append(append([]string{}, have.Lines...), g.Lines...)
		have.Loosens = append(append([]string{}, have.Loosens...), g.Loosens...)
		out[n] = have
	}
	return out
}
