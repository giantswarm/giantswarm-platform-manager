package verify

// The live comparison: the definition's probes of the running installation
// (render.Result.Probes), executed as the person through a Cluster, grouped
// into the live dimensions of features.yaml with the same three marks. This
// is the second registration's tool, verify_installation; the repository
// comparison stays with verify_capability, and Merge joins the two.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fluxcd/pkg/chartutil"
	"github.com/opencontainers/go-digest"
	"gopkg.in/yaml.v3"
	"helm.sh/helm/v4/pkg/chart/common"

	"github.com/giantswarm/giantswarm-platform-manager/definitions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/plan"
	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// Cluster reads one installation's objects as the person: the loop-back
// through muster's kubernetes tools in production, a fake in tests. resource
// is a kind or kind.group as the render's probes name it; shape is how much
// of the object the check reads, and tail how many of a pod's last log lines.
// List reads every namespace where namespace is empty. APIResources is API
// discovery: the resources the apiserver serves of the group, each at the
// version discovery lists it at. AtGeneration says whether the object's
// metadata.generation is generation: mcp-kubernetes leaves
// metadata.generation out of every output but the whole object, and the whole
// object of a HelmRelease is past its response cap, so the read asks the tool
// to match the generation instead of to answer it.
type Cluster interface {
	Get(ctx context.Context, namespace, resource, name string, shape Shape) (map[string]any, error)
	List(ctx context.Context, namespace, resource, labelSelector string, shape Shape) ([]map[string]any, error)
	APIResources(ctx context.Context, group string) ([]APIResource, error)
	AtGeneration(ctx context.Context, namespace, resource, name string, generation int64) (bool, error)
}

// APIResource is one resource API discovery lists: its plural name, its
// group and the version it is listed at.
type APIResource struct {
	Name, Group, Version string
}

// Shape is how much of an object a check reads, and so how much a read asks
// the installation's kubernetes tool for. mcp-kubernetes answers a call up to
// a limit (128 KiB) and refuses a larger answer whole, and an object as the
// apiserver holds it — a HelmRelease with its history, its values and the
// last-applied configuration — is past it; a check asks for what it reads.
type Shape string

const (
	// Readiness is the object without its bulk: the conditions and the
	// revision, a workload's selector, a pod's phase, the keys of a Secret's
	// data — what every check but a drift probe reads. A HelmRelease's values
	// and history, a workload's long environment and every object's managed
	// fields and last-applied configuration are not part of it.
	Readiness Shape = "readiness"
	// Configuration is the object with every value it carries — a
	// HelmRelease's spec.values and valuesFrom, a ConfigMap's data, a
	// workload's arguments — and only the apiserver's bookkeeping (managed
	// fields, the last-applied configuration, condition timestamps) left out:
	// what a drift probe compares.
	Configuration Shape = "configuration"
	// Manifest is the object whole, its managed fields included: when each
	// field manager last changed what it owns — what a check of when a
	// Secret's data changed reads. The kubernetes tool masks a Secret's
	// values in every shape; a HelmRelease with its history is past the
	// tool's answer in this one, so only small objects are read so.
	Manifest Shape = "manifest"
)

// Forbidden is the apiserver refusing a read as the person: a result, never
// a failure of the installation.
type Forbidden struct {
	Person string
	Reason string
}

func (e *Forbidden) Error() string { return "forbidden for " + e.Person + ": " + e.Reason }

// AuthRequired is muster's answer when the person's session is not
// connected to the installation's kubernetes server: no account there, or
// the exchange at its Dex failed. Relayed inside the result as muster said it.
type AuthRequired struct {
	Server  string `json:"server"`
	URL     string `json:"authUrl,omitempty"`
	Message string `json:"message"`
}

func (e *AuthRequired) Error() string { return e.Message }

// NotConnected opens the message of a check muster's auth_required left
// unread; the dimension's LiveResult carries muster's answer.
const NotConnected = "not connected to the installation in muster"

// ErrNotFound is an object the installation does not have.
var ErrNotFound = errors.New("not found")

// NoServer is muster refusing a read because it registers no server of the
// kubernetes family for the installation in the person's session: a refusal
// of the read, never an object the installation lacks.
type NoServer struct {
	Server string
}

func (e *NoServer) Error() string {
	return fmt.Sprintf("%s%q for this session", NoServerPrefix, e.Server)
}

// NoServerPrefix opens the message of a check NoServer left unread.
const NoServerPrefix = "muster registers no server "

// ReasonBrowseOnly is the message of a check NoServer left unread on an
// installation the hub keeps to browsing (LiveOptions.BrowseOnly): muster
// never registers its servers, so no read is missing.
const ReasonBrowseOnly = "not read by design: the installation is browse-only (policy federation.browseOnly) and the hub registers none of its servers in muster"

// TooLarge is the installation's kubernetes tool refusing to answer a read
// whole: mcp-kubernetes caps a tool's answer and answers response_too_large
// in place of a truncated object. A result of how much the check
// asked for, never of the installation.
type TooLarge struct {
	Bytes int
	Limit int
}

func (e *TooLarge) Error() string {
	return fmt.Sprintf("the object is larger than mcp-kubernetes answers (%s, the limit is %s): the check asks for too much", kib(e.Bytes), kib(e.Limit))
}

// kib is n bytes in KiB, rounded.
func kib(n int) string { return strconv.Itoa((n+512)/1024) + " KiB" }

// The bounds of one live verify's reads through muster. A read answers in a
// second or two when the installation's kubernetes tool is up; one that
// waits on a server between sessions, a tunnel or an apiserver that does not
// answer would otherwise hold the whole call until the caller's deadline
// (platformctl's default of 5 minutes) with no word about what hung. A read
// that does not answer within ReadTimeout is not checked, naming the object
// and the bound; once ReadBudget of one verify has gone into reads, the
// checks left are not read, naming the last read that did not answer — so
// every call answers what it has, well within the caller's deadline.
const (
	ReadTimeout = 20 * time.Second
	ReadBudget  = 2 * time.Minute
)

// Timeout is a read that did not answer within its bound: a result of the
// path to the installation — muster, the tunnel, its kubernetes tool, the
// apiserver — never of the installation's objects.
type Timeout struct {
	// What names the read: the object, the discovery.
	What  string
	After time.Duration
}

func (e *Timeout) Error() string {
	return fmt.Sprintf("no answer within %s from %s", e.After.Round(time.Millisecond), e.What)
}

// BudgetSpent is a read not started: the live verify's read budget went into
// reads that did not answer, and this check is left unread rather than
// holding the call.
type BudgetSpent struct {
	Budget time.Duration
	// Hung names the last read that did not answer.
	Hung string
}

func (e *BudgetSpent) Error() string {
	return fmt.Sprintf("not read: the live verify's read budget of %s is spent; the last read that did not answer: %s", e.Budget.Round(time.Millisecond), e.Hung)
}

// reader bounds the reads of one live verify through a Cluster: each within
// the read timeout, all within the budget, and remembers what did not answer
// for the checks that follow.
type reader struct {
	c        Cluster
	timeout  time.Duration
	budget   time.Duration
	deadline time.Time
	mu       sync.Mutex
	hung     string
}

// newReader bounds c with opts' bounds, the defaults where opts leave them.
func newReader(c Cluster, opts LiveOptions) *reader {
	timeout, budget := opts.ReadTimeout, opts.ReadBudget
	if timeout <= 0 {
		timeout = ReadTimeout
	}
	if budget <= 0 {
		budget = ReadBudget
	}
	return &reader{c: c, timeout: timeout, budget: budget, deadline: time.Now().Add(budget)}
}

// read runs one read of what under the bounds: the smaller of the read
// timeout and what is left of the budget; none once the budget is spent.
func (r *reader) read(ctx context.Context, what string, do func(context.Context) error) error {
	remaining := time.Until(r.deadline)
	if remaining <= 0 {
		return &BudgetSpent{Budget: r.budget, Hung: r.lastHung()}
	}
	bound := min(r.timeout, remaining)
	rctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	err := do(rctx)
	if err != nil && errors.Is(rctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		r.mu.Lock()
		r.hung = what
		r.mu.Unlock()
		return &Timeout{What: what, After: bound}
	}
	return err
}

func (r *reader) lastHung() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hung == "" {
		return "none: the reads answered and the budget went into them"
	}
	return r.hung
}

func (r *reader) Get(ctx context.Context, namespace, resource, name string, shape Shape) (map[string]any, error) {
	var out map[string]any
	err := r.read(ctx, resource+" "+namespace+"/"+name, func(ctx context.Context) (err error) {
		out, err = r.c.Get(ctx, namespace, resource, name, shape)
		return err
	})
	return out, err
}

func (r *reader) List(ctx context.Context, namespace, resource, labelSelector string, shape Shape) ([]map[string]any, error) {
	var out []map[string]any
	what := "the " + resource + " objects in " + namespace
	if labelSelector != "" {
		what += " matching " + labelSelector
	}
	err := r.read(ctx, what, func(ctx context.Context) (err error) {
		out, err = r.c.List(ctx, namespace, resource, labelSelector, shape)
		return err
	})
	return out, err
}

func (r *reader) APIResources(ctx context.Context, group string) ([]APIResource, error) {
	var out []APIResource
	err := r.read(ctx, "the discovery of the API group "+group, func(ctx context.Context) (err error) {
		out, err = r.c.APIResources(ctx, group)
		return err
	})
	return out, err
}

func (r *reader) AtGeneration(ctx context.Context, namespace, resource, name string, generation int64) (bool, error) {
	var out bool
	err := r.read(ctx, "the generation of "+resource+" "+namespace+"/"+name, func(ctx context.Context) (err error) {
		out, err = r.c.AtGeneration(ctx, namespace, resource, name, generation)
		return err
	})
	return out, err
}

// The reasons a dimension is not checked on the live path.
const (
	// ReasonRepositorySide: a dimension of the files or an anonymous probe,
	// which verify_capability answers.
	ReasonRepositorySide = "compared against the repositories by verify_capability"
	// ReasonNoProbe: the render declares no probe for the dimension with the
	// inputs on record (kagent's dimensions with kagent off).
	ReasonNoProbe = "the render declares no probe for this dimension with the inputs on record"
	// ReasonNoValuesFile: a drift probe needs the rendered values file and
	// the definition renders none.
	ReasonNoValuesFile = "the definition renders no values file to compare the live values against"
)

// Check is one probe's outcome on one object or URL of the installation.
type Check struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Resource  string `json:"resource,omitempty"`
	Name      string `json:"name,omitempty"`
	URL       string `json:"url,omitempty"`
	Mark      Mark   `json:"mark"`
	// Message is what was seen, in one line: the condition and its message,
	// the status code, the apiserver's refusal, the number of differences.
	Message string `json:"message,omitempty"`
	// Detail is what the message rests on when that is more than the one
	// line: the transport's error behind a target unreachable from the manager.
	Detail string `json:"detail,omitempty"`
	// Note is the definition's sentence next to the probe.
	Note string `json:"note,omitempty"`
	// Revision is the revision a Flux object reports as applied or attempted
	// (a Kustomization's source revision, a HelmRelease's chart version),
	// when the object carries one: the rollout watch reads it.
	Revision string `json:"revision,omitempty"`
	// Failed says the object will not reach the condition on its own: a
	// HelmRelease whose last release failed (releaseFailure), the message
	// naming Flux's verdict. The rollout watch reads it: the stage is
	// failed, not rolling out.
	Failed bool `json:"failed,omitempty"`
	// Source is the URL of the Flux GitRepository a Konfiguration renders
	// from (its spec.url): the repository whose commit Revision is. The
	// rollout watch holds Revision against the merge commit of a pull
	// request on that repository.
	Source string `json:"source,omitempty"`
	// Releases are the release history of a HelmRelease whose whole values a
	// drift probe compares (status.history), newest first, kept for the
	// rollout watch (LiveOptions.Rollout) only: the watch reads from them
	// whether the release ran a Helm release with new values since a merge.
	// Not nil on such a check, empty where the HelmRelease was not read or
	// keeps no history; nil on every other check.
	Releases []Release `json:"releases,omitempty"`
	// Created is when the HelmRelease of Releases was created
	// (metadata.creationTimestamp), kept for the rollout watch with them: a
	// HelmRelease created after a merge ran no release at it.
	Created *time.Time `json:"created,omitempty"`
	// CarriesValues says the newest release of Releases was deployed with the
	// values the HelmRelease reads now: helm-controller's own test of a
	// release in sync with its values (VerifyRelease, fluxcd/pkg/chartutil
	// VerifyValues against the release's configDigest), so Flux owes it no
	// upgrade for them. False where the values are composed from what this
	// read does not hold as helm-controller does: a Secret, a targetPath.
	CarriesValues bool `json:"carriesValues,omitempty"`
	// FluxCheck is helm-controller's last check of the HelmRelease of
	// Releases as one read saw it, kept for the rollout watch: nil where the
	// read was not made whole (an object refused, too large, or a values
	// source written during the read).
	FluxCheck *FluxCheck `json:"fluxCheck,omitempty"`
}

// FluxCheck is what a HelmRelease says of helm-controller's last check of
// it, read between two reads of its valuesFrom sources that found the same
// versions. helm-controller adds the Reconciling condition and writes the
// status when a check starts, composes the values and records their digest
// (lastAttemptedConfigDigest) before it decides whether to upgrade, and
// removes the condition and writes the status when the check ends; it checks
// one HelmRelease at a time. So a status write without Reconciling is the
// end of a finished check, and a later one ends a check that started after
// it.
type FluxCheck struct {
	// Sources are the resourceVersions of the HelmRelease's valuesFrom
	// sources, "kind/name=version" joined by commas, "-" for a source that
	// is not there; the same before and after the HelmRelease was read.
	Sources string `json:"sources"`
	// Generation is the HelmRelease's metadata.generation.
	Generation int64 `json:"generation"`
	// Status is the digest of the HelmRelease's status but its
	// lastAttemptedConfigDigest: a check that composes the values and finds
	// the release in sync leaves the rest as it was (it adds Reconciling and
	// removes it), while any other write of the status changes it: a
	// condition and its transition time, the history, lastHandledReconcileAt.
	Status string `json:"status"`
	// Written is when helm-controller last wrote the status
	// (metadata.managedFields), "" where no such write is recorded. Only its
	// change between two reads is used, never its order against another
	// clock.
	Written string `json:"written,omitempty"`
	// Checking says a check is under way: the Reconciling condition is there.
	Checking bool `json:"checking,omitempty"`
	// Settled says the last check finished on this generation: Ready is True
	// and observes metadata.generation, and the HelmRelease is not suspended.
	Settled bool `json:"settled,omitempty"`
	// InSync says the values helm-controller composed in its last check have
	// the digest of the newest release, deployed (lastAttemptedConfigDigest
	// equal to status.history's newest configDigest).
	InSync bool `json:"inSync,omitempty"`
}

// Release is one entry of a HelmRelease's release history as Flux keeps it
// (status.history, helm-controller's Snapshot): the Helm release's version
// and status, when it was last deployed, and the digest of the values it
// was deployed with (configDigest). A change of the values a HelmRelease
// reads through valuesFrom leaves its generation as it was; the next
// release's digest is what tells it.
type Release struct {
	Version      int        `json:"version"`
	Status       string     `json:"status,omitempty"`
	Deployed     *time.Time `json:"deployed,omitempty"`
	ConfigDigest string     `json:"configDigest,omitempty"`
}

// LiveResult is what a live dimension's probes answered.
type LiveResult struct {
	Checks []Check `json:"checks"`
	// AuthRequired is muster's answer for the installation when the person's
	// session is not connected to it, as muster said it.
	AuthRequired *AuthRequired `json:"authRequired,omitempty"`
}

// LiveOptions shape one live verify.
type LiveOptions struct {
	Definition installations.Capability
	// Installation is the management cluster verified, by name.
	Installation string
	// State is the state on record the result starts from; drifted and
	// waiting for the customer replace it.
	State  installations.State
	Inputs Inputs
	// DeferredPairs are the generated pairs omitted by this Action's commit.
	DeferredPairs []string
	// Generated are the generated values this Action's commit rendered, by
	// name; nil where the record does not say. A paired value the render
	// holds and Generated lacks is deferred as well: the probes read the
	// pairs the commit wrote, not one a later definition added.
	Generated []string
	// Kept are the entries of the audience lists kept beside the render
	// (plan.LiveKept): the Action's, which the commit wrote, or the handed-over
	// inputs', which the files on record keep. The drift probes hold the live
	// objects against render and kept entries.
	Kept []plan.Kept
	// Committed are the leaves of the values file an action's merge left on
	// record (ValuesLeaves), CommittedBy that action, and OwnInputs whether
	// Inputs are that action's own on record. A live value off the render
	// that is what the commit left at its leaf (committedAs) is the render's
	// change since the commit, not drift: planned, out of date (outOfDate) —
	// at a leaf an input drives only with the action's own inputs, since one
	// handed over differs by input. Once a check reads a difference so, with
	// the action's own inputs, the leaves the commit left that the render no
	// longer carries are held against the live values as well (unrendered).
	// nil where no commit was read: the render alone is the measure.
	Committed   map[string]string
	CommittedBy string
	OwnInputs   bool
	// Cluster reads the installation as the person; nil when there are no
	// inputs on record (nothing is read then).
	Cluster Cluster
	// Probes sends the HTTP probes; nil is a client that does not follow redirects.
	Probes *http.Client
	// Person names who the reads run as, in a forbidden result.
	Person string
	// AnonymousProbes runs the definition's anonymous HTTP probes here too,
	// direct — the rollout watch's whole picture in one result. Off, they
	// read not checked: verify_capability's, on the repository side.
	AnonymousProbes bool
	// Rollout keeps what the rollout watch proves the merged revision runs
	// by: the release history of the HelmRelease a drift probe reads whole
	// (Check.Releases). The Konfiguration's source is kept either way
	// (Check.Source).
	Rollout bool
	// BrowseOnly says the hub keeps the installation to browsing: a read
	// muster refuses for want of its server is not checked by design
	// (ReasonBrowseOnly).
	BrowseOnly bool
	// ReadTimeout and ReadBudget bound the reads through Cluster (ReadTimeout,
	// ReadBudget); zero is the default.
	ReadTimeout time.Duration
	ReadBudget  time.Duration
	// Log takes one line per check with its duration (live_check), so a
	// slow call is attributable after the fact; nil logs nothing.
	Log *slog.Logger
}

// CompareLive answers the live verify of opts' installation: every live
// dimension from its probes, every other dimension not checked here.
func CompareLive(ctx context.Context, opts LiveOptions) Result {
	r := Result{Installation: opts.Installation, Capability: opts.Definition.Name,
		State: opts.State, Inputs: opts.Inputs, Features: []Feature{}, Summary: map[Mark]int{}}
	feats, err := definitions.Features(opts.Definition.Name)
	if err != nil {
		r.Refused = err.Error()
		return r
	}
	anonymous, err := definitions.Probes(opts.Definition.Name)
	if err != nil {
		r.Refused = err.Error()
		return r
	}
	var lv *liveRender
	if opts.Inputs.Values != nil {
		if lv, err = renderLive(opts); err != nil {
			r.Refused = render.Reason(err)
			lv = nil
		}
	}
	x := &executor{opts: opts, lv: lv, refused: r.Refused, pr: newProber(opts.Probes)}
	x.pr.planned, x.pr.private = opts.Inputs.Planned, Private(opts.Inputs.Values)
	x.sendHTTP(ctx)
	held := map[string]bool{}
	var clients []plan.DexClient
	if lv != nil {
		clients = lv.dexClients
		for _, a := range lv.actions {
			if a.State == render.WaitingForCustomer && a.Dimension != "" {
				held[a.Dimension] = true
			}
		}
	}
	var probed []Dimension
	if opts.AnonymousProbes {
		probed = x.pr.probeAll(ctx, probeData(opts.Installation, inputString(opts.Inputs.Values, "installation", "baseDomain"), opts.Inputs.Values), clients, lv != nil, anonymous)
	}
	drifted, heldDrift := 0, 0
	for _, fd := range feats {
		f := Feature{ID: fd.ID, Title: fd.Title, Marks: map[Mark]int{}, Dimensions: []Dimension{}}
		for _, d := range fd.Dimensions {
			dim := Dimension{ID: d.ID, Kind: d.Kind, Key: d.Key, Mark: NotChecked, Reason: ReasonRepositorySide}
			if d.Kind == definitions.KindLive {
				dim = x.dimension(ctx, d)
			}
			if dim.Mark == Drifted {
				drifted++
				if held[dim.ID] {
					heldDrift++
				}
			}
			f.Dimensions = append(f.Dimensions, dim)
		}
		for i, p := range anonymous {
			if p.Feature != fd.ID {
				continue
			}
			dim := Dimension{ID: p.ID, Kind: definitions.KindProbe, Key: p.Key, Mark: NotChecked, Reason: ReasonRepositorySide}
			if probed != nil {
				dim = probed[i]
				if dim.Mark == Drifted {
					drifted++
				}
			}
			f.Dimensions = append(f.Dimensions, dim)
		}
		for _, d := range f.Dimensions {
			f.count(d, r.Summary, &r.ByDesign)
		}
		f.Mark = rollUp(f.Dimensions)
		r.Features = append(r.Features, f)
	}
	switch {
	case drifted > 0 && drifted == heldDrift:
		r.State = installations.StateWaitingForCustomer
	case drifted > 0:
		r.State = installations.StateDrifted
	}
	return r
}

// Merge joins the repository comparison and the live comparison of one
// installation into the one result a person reads: per dimension the one
// that checked it, the live result's word on a live dimension; drifted and
// waiting for the customer from either side.
func Merge(repo, live Result) Result {
	out := repo
	out.Features, out.Summary, out.ByDesign = []Feature{}, map[Mark]int{}, 0
	out.LiveCaller = live.Caller
	byID := map[string]Dimension{}
	for _, f := range live.Features {
		for _, d := range f.Dimensions {
			byID[d.ID] = d
		}
	}
	for _, f := range repo.Features {
		nf := Feature{ID: f.ID, Title: f.Title, Marks: map[Mark]int{}, Dimensions: []Dimension{}}
		for _, d := range f.Dimensions {
			if ld, ok := byID[d.ID]; ok && d.Mark == NotChecked && (ld.Mark != NotChecked || d.Kind == definitions.KindLive) {
				d = ld
			}
			nf.Dimensions = append(nf.Dimensions, d)
			nf.count(d, out.Summary, &out.ByDesign)
		}
		nf.Mark = rollUp(nf.Dimensions)
		out.Features = append(out.Features, nf)
	}
	switch {
	case live.State == installations.StateDrifted:
		out.State = live.State
	case live.State == installations.StateWaitingForCustomer && out.State != installations.StateDrifted:
		out.State = live.State
	}
	if out.Refused == "" {
		out.Refused = live.Refused
	}
	out.CustomerActions = out.HoldCustomerActions(out.CustomerActions)
	return out
}

// liveRender is the render from the inputs on record as the live comparison
// reads it: the probes and actions, and the values file flattened with the
// input every leaf is driven by.
type liveRender struct {
	probes  []render.Probe
	actions []render.Action
	// values is the rendered values file (the capability's
	// configmap-values.yaml.patch) flattened; nil when the definition
	// renders none. driven names the input behind each of its leaves.
	values map[string]string
	driven map[string]string
	// committed are LiveOptions.Committed with the kept entries laid over
	// as values is (withKept): the leaves the live values are held against
	// where the commit, not the render, is the measure. nil without them.
	committed map[string]string
	// dexClients are the clients the rendered dex patch declares: what the
	// anonymous per-client probes run for.
	dexClients []plan.DexClient
	// file is the values file as the capability's removals and migrations
	// name it (the configmap: keys), with the keys read under the
	// installation's facts: a rendered leaf the live object lacks under a
	// key the migrations name is the planned addition it is on the record —
	// a definition released after the values on the installation were
	// written, the next reconcile's — not drift. nil without a values file.
	file      *fileDiff
	rms, migs plannedKeys
}

// plannedChange is the reason a live difference is a planned change, the
// way planned reads one on the record: a leaf the live object lacks under a
// key the migrations name, or a scalar merged as a set whose only change is
// entries the migrations add; nothing for a leaf the live object holds with
// another value, or lacks under no key.
func (lv *liveRender) plannedChange(d *Difference) string {
	if lv.file == nil {
		return ""
	}
	return planned(lv.file, d, lv.rms, lv.migs)
}

// valuesKey stands for the values file in the flat maps attribution works on.
const valuesKey = "values"

// renderLive renders the inputs on record for the live comparison.
func renderLive(opts LiveOptions) (*liveRender, error) {
	res, in, flat, err := renderValues(opts.Definition, opts.Inputs.Values, opts.DeferredPairs, opts.Generated)
	if err != nil {
		return nil, err
	}
	withKept(flat[valuesKey], opts.Kept, ValuesSuffix(opts.Definition.Name))
	lv := &liveRender{probes: res.Probes, actions: res.Actions, values: flat[valuesKey]}
	if opts.Committed != nil {
		lv.committed = maps.Clone(opts.Committed)
		withKept(lv.committed, opts.Kept, ValuesSuffix(opts.Definition.Name))
	}
	for _, files := range res.Files {
		for path, f := range files {
			if strings.HasSuffix(path, dexPatchSuffix) {
				lv.dexClients = plan.DexClients(f.Content, in)
			}
			if strings.HasSuffix(path, ValuesSuffix(opts.Definition.Name)) {
				lv.file = &fileDiff{path: path, kind: kindOf(path), documents: flattenLines(string(f.Content)).documents}
			}
		}
	}
	if lv.file != nil {
		if lv.rms, lv.migs, err = plannedKeysOf(opts.Definition.Name, liveFacts(opts.Inputs.Values)); err != nil {
			return nil, err
		}
	}
	if lv.values != nil {
		inputs, err := drivenInputs(opts.Definition, opts.Inputs)
		if err != nil {
			return nil, err
		}
		// The resets' leaves are not attributed here: a leaf the render
		// lacks is no live difference (executor.differences reads the
		// rendered leaves only), so resetLeaves has nothing to name.
		lv.driven, _ = drivenPaths(opts.Inputs.Values, opts.Inputs.ReadBack, inputs, flat, func(values map[string]any) (map[string]map[string]string, error) {
			_, _, other, err := renderValues(opts.Definition, values, opts.DeferredPairs, opts.Generated)
			withKept(other[valuesKey], opts.Kept, ValuesSuffix(opts.Definition.Name))
			return other, err
		})
	}
	return lv, nil
}

// withKept restores recorded audience identifiers in rendered lists and
// replaces issuer leaves with the committed list's digest. The digest checks
// omitted permissions and extra issuers without storing configuration values.
func withKept(values map[string]string, kept []plan.Kept, file string) {
	if values == nil {
		return
	}
	for _, k := range kept {
		if issuerSnapshot(k) {
			clearSubtree(values, k.List)
			values[k.List] = k.Digest
			continue
		}
		if plan.JoinedList(file, k.List) {
			if v, ok := values[k.List]; ok && !slices.Contains(plan.SplitJoined(v), k.Entry) {
				values[k.List] = v + "," + k.Entry
			}
			continue
		}
		key := k.List + "[" + k.Entry + "]"
		if _, ok := values[key]; ok || !hasPrefixKey(values, k.List+"[") {
			continue
		}
		values[key] = k.Entry
	}
}

func issuerSnapshot(kept plan.Kept) bool {
	return kept.List == plan.ListTrustedIssuers && kept.Digest != ""
}

func clearSubtree(values map[string]string, path string) {
	for key := range values {
		if key == path || strings.HasPrefix(key, path+".") || strings.HasPrefix(key, path+"[") {
			delete(values, key)
		}
	}
}

// hasPrefixKey says whether a key of m starts with prefix.
func hasPrefixKey(m map[string]string, prefix string) bool {
	for k := range m {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

// dexPatchSuffix ends the path of the rendered dex-app values patch, the
// file that declares the Dex clients.
const dexPatchSuffix = "/apps/dex-app/configmap-values.yaml.patch"

// ValuesLeaves are the leaves of a values file's content by the paths the
// differences of a live drift check name them with.
func ValuesLeaves(content string) map[string]string {
	return flattenYAML(content)
}

// ValuesSuffix ends the path of the capability's rendered values file, the
// one the drift probes hold the live values against.
func ValuesSuffix(capability string) string {
	return "/apps/" + capability + "/" + configMapPatch
}

// liveFacts are the installation's facts the planned keys are read under
// on the live path, from the inputs on record: the base domain.
func liveFacts(values map[string]any) facts {
	return facts{factDomain: inputString(values, "installation", "baseDomain")}
}

// plannedKeysOf reads the capability's removals and migrations under the
// installation's facts.
func plannedKeysOf(capability string, f facts) (rms, migs plannedKeys, err error) {
	removals, err := definitions.Removals(capability)
	if err != nil {
		return nil, nil, err
	}
	migrations, err := definitions.Migrations(capability)
	if err != nil {
		return nil, nil, err
	}
	return readRemovals(removals, f), readMigrations(migrations, f), nil
}

// renderValues renders values without the deferred pairs and, where
// generated is not nil, without the paired values it lacks, and flattens the
// definition's values file under valuesKey; a definition without one
// flattens nothing.
func renderValues(def installations.Capability, values map[string]any, deferred, generated []string) (*render.Result, render.Input, map[string]map[string]string, error) {
	in, err := def.Parse(values)
	if err != nil {
		return nil, nil, nil, err
	}
	res, err := def.Render(values, in.SuppliedMarkers(), render.ModeCompare)
	if err != nil {
		return nil, nil, nil, err
	}
	if generated != nil {
		deferred = withUnrendered(res, deferred, generated)
	}
	if len(deferred) > 0 {
		pairs := make([]plan.DeferredPair, len(deferred))
		for index, name := range deferred {
			pairs[index].Name = name
		}
		res, err = (plan.Installation{DeferredPairs: pairs}).ApplyDeferrals(res)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	suffix := ValuesSuffix(def.Name)
	flat := map[string]map[string]string{}
	for _, files := range res.Files {
		for path, f := range files {
			if strings.HasSuffix(path, suffix) {
				flat[valuesKey] = flattenYAML(string(f.Content))
			}
		}
	}
	return res, in, flat, nil
}

// withUnrendered is deferred with every paired value of res that generated
// does not name.
func withUnrendered(res *render.Result, deferred, generated []string) []string {
	deferred = slices.Clone(deferred)
	for _, files := range res.Files {
		for _, f := range files {
			for _, g := range f.Generated {
				if g.Peer != nil && !slices.Contains(generated, g.Name) && !slices.Contains(deferred, g.Name) {
					deferred = append(deferred, g.Name)
				}
			}
		}
	}
	sort.Strings(deferred)
	return deferred
}

// inputString reads a string leaf of the inputs on record by path.
func inputString(values map[string]any, path ...string) string {
	s, _ := dig(values, path...).(string)
	return s
}

// executor runs the probes of one live verify.
type executor struct {
	opts    LiveOptions
	lv      *liveRender
	refused string
	pr      *prober
	// reads bounds the reads through opts.Cluster (reader); nil without a
	// cluster.
	reads *reader
	// http holds the render's HTTP probes' checks by index into lv.probes,
	// sent all at once by sendHTTP before any dimension is built: a host
	// unreachable from the manager is waited for once, not in every
	// dimension in turn. The zero Check at the index of every other probe.
	http []Check
}

// sendHTTP runs the render's HTTP probes, all at once and under one deadline
// for the phase, into x.http.
func (x *executor) sendHTTP(ctx context.Context) {
	if x.lv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, ProbePhaseTimeout)
	defer cancel()
	x.http = make([]Check, len(x.lv.probes))
	var wg sync.WaitGroup
	for i, p := range x.lv.probes {
		if p.Kind != render.HTTP {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			x.http[i] = check(p)
			x.pr.answer(ctx, &x.http[i], p)
			if reason := x.pr.planned.probeClient(p.URL); reason != "" && x.http[i].Mark == Drifted {
				x.http[i].Mark, x.http[i].Message = Planned, withPlanned(x.http[i].Message, reason)
			}
		}()
	}
	wg.Wait()
}

// check is the check of probe p before it ran.
func check(p render.Probe) Check {
	return Check{Kind: string(p.Kind), Namespace: p.Namespace, Resource: p.Resource, Name: p.Name, URL: p.URL, Mark: NotChecked, Note: p.Expect.Note}
}

// dimension runs every probe of the live dimension d and rolls them up.
func (x *executor) dimension(ctx context.Context, d definitions.Dimension) Dimension {
	dim := Dimension{ID: d.ID, Kind: d.Kind, Key: d.Key, Mark: NotChecked}
	switch {
	case x.refused != "":
		dim.Reason = x.refused
		return dim
	case x.lv == nil:
		dim.Reason = ReasonNoRender
		return dim
	}
	live := &LiveResult{Checks: []Check{}}
	for i, p := range x.lv.probes {
		if p.ID != d.ID {
			continue
		}
		var c Check
		var diffs []Difference
		var auth *AuthRequired
		if p.Kind == render.HTTP {
			c = x.http[i]
		} else {
			start := time.Now()
			c, diffs, auth = x.run(ctx, p)
			x.logCheck(p, c, time.Since(start))
		}
		live.Checks = append(live.Checks, c)
		dim.Differences = append(dim.Differences, diffs...)
		if auth != nil && live.AuthRequired == nil {
			live.AuthRequired = auth
		}
	}
	if len(live.Checks) == 0 {
		dim.Reason = ReasonNoProbe
		return dim
	}
	dim.Live = live
	dim.Mark, dim.Reason, dim.Detail = checkRollUp(live.Checks)
	dim.ByDesign = dim.Mark == NotChecked && byDesign(live.Checks)
	sort.Slice(dim.Differences, func(i, j int) bool {
		return dim.Differences[i].Object+dim.Differences[i].Path < dim.Differences[j].Object+dim.Differences[j].Path
	})
	return dim
}

// checkRollUp is a dimension's mark from its checks: drifted when any is,
// differs by input when any does, else not checked when any object could not
// be read or probe target reached — a dimension only partly read never claims
// as defined — with that check's message as the reason and its detail as the
// detail, else as defined.
func checkRollUp(checks []Check) (Mark, string, string) {
	seen := map[Mark]*Check{}
	for i := range checks {
		if _, ok := seen[checks[i].Mark]; !ok {
			seen[checks[i].Mark] = &checks[i]
		}
	}
	for _, m := range []Mark{Drifted, DiffersByInput, Planned} {
		if _, ok := seen[m]; ok {
			return m, "", ""
		}
	}
	if c, ok := seen[NotChecked]; ok {
		return NotChecked, c.Message, c.Detail
	}
	return AsDefined, "", ""
}

// byDesign says every check not checked is so only by design
// (NotCheckedByDesign), and one is.
func byDesign(checks []Check) bool {
	found := false
	for _, c := range checks {
		if c.Mark != NotChecked {
			continue
		}
		if !NotCheckedByDesign(c) {
			return false
		}
		found = true
	}
	return found
}

// NotCheckedByDesign says whether c is not checked only because the manager
// does not reach the installation by design: a private installation's host
// (ReasonPrivate), a browse-only installation's objects (ReasonBrowseOnly).
func NotCheckedByDesign(c Check) bool {
	return c.Mark == NotChecked && (strings.HasPrefix(c.Message, ReasonPrivate) || c.Message == ReasonBrowseOnly)
}

// logCheck writes one line for a check of the installation's objects: the
// probe, what it read, its mark and how long the reads took — what a call
// that ran into a deadline is attributed by.
func (x *executor) logCheck(p render.Probe, c Check, took time.Duration) {
	if x.opts.Log == nil {
		return
	}
	x.opts.Log.Info("live_check", "installation", x.opts.Installation, "probe", p.ID, "kind", p.Kind, "resource", p.Resource, "namespace", p.Namespace, "name", p.Name, "mark", c.Mark, "message", c.Message, "duration_ms", took.Milliseconds())
}

// cluster is the installation's reads, bounded (reader); nil without one.
func (x *executor) cluster() Cluster {
	if x.reads == nil && x.opts.Cluster != nil {
		x.reads = newReader(x.opts.Cluster, x.opts)
	}
	if x.reads == nil {
		return nil
	}
	return x.reads
}

// run executes one probe of the installation's objects: the check, the
// differences a drift probe found, and muster's auth_required when the
// installation is not connected. The HTTP probes are sendHTTP's.
func (x *executor) run(ctx context.Context, p render.Probe) (Check, []Difference, *AuthRequired) {
	c := check(p)
	if x.cluster() == nil {
		c.Message = ReasonNoRender
		return c, nil, nil
	}
	var diffs []Difference
	var err error
	switch p.Kind {
	case render.HelmReleaseReady:
		err = x.condition(ctx, &c, p, "Ready", "True")
	case render.Condition:
		err = x.condition(ctx, &c, p, p.Expect.Condition, p.Expect.ConditionStatus)
	case render.AnyCondition:
		err = x.anyCondition(ctx, &c, p)
	case render.ResourcePresent:
		err = x.present(ctx, &c, p)
	case render.PodsRunning:
		err = x.podsRunning(ctx, &c, p)
	case render.Drift:
		diffs, err = x.drift(ctx, &c, p)
	case render.APIServed:
		err = x.apiServed(ctx, &c, p)
	case render.SecretLoaded:
		err = x.secretLoaded(ctx, &c, p)
	case render.SourceFollowed:
		err = x.sourceFollowed(ctx, &c, p, time.Now())
	case render.NoneNames:
		err = x.noneNames(ctx, &c, p)
	default:
		c.Message = "probe kind " + string(p.Kind) + " is not one this verify runs"
	}
	if err == nil {
		return c, diffs, nil
	}
	var forbidden *Forbidden
	var auth *AuthRequired
	var noServer *NoServer
	switch {
	case errors.As(err, &auth):
		c.Mark, c.Message = NotChecked, NotConnected+": "+firstLine(auth.Message)
		return c, nil, auth
	case errors.As(err, &noServer):
		c.Mark, c.Message = NotChecked, noServer.Error()
		if x.opts.BrowseOnly {
			c.Message = ReasonBrowseOnly
		}
	case errors.As(err, &forbidden):
		c.Mark, c.Message = NotChecked, forbidden.Error()
	case errors.Is(err, ErrNotFound):
		what := strings.TrimPrefix(err.Error(), ErrNotFound.Error()+": ")
		c.Mark, c.Message = Drifted, "does not exist: "+what
		if reason := x.opts.Inputs.Planned.object(p.Resource, p.Namespace, p.Name); reason != "" {
			c.Mark, c.Message = Planned, withPlanned("does not exist yet: "+what, reason)
		}
	default:
		c.Mark, c.Message = NotChecked, err.Error()
	}
	return c, nil, nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

// condition marks the object's condition against the expected status. A
// HelmRelease off it whose last release failed is marked failed, Flux's
// verdict appended to the message (releaseFailure). A Flux object at the
// expected status that Flux observed at an earlier generation than the
// object's reads rolling (observedCurrent).
func (x *executor) condition(ctx context.Context, c *Check, p render.Probe, condition, status string) error {
	obj, err := x.cluster().Get(ctx, p.Namespace, p.Resource, p.Name, Readiness)
	if err != nil {
		return err
	}
	m := conditionEntry(obj, condition)
	got, _ := m["status"].(string)
	c.Revision = revisionOf(obj)
	switch {
	case m == nil:
		c.Mark, c.Message = Drifted, "no "+condition+" condition"
	case got == status:
		c.Mark, c.Message = AsDefined, condition+"="+got
		if FluxObject(p.Resource) {
			if err := x.observedCurrent(ctx, c, p, obj, m); err != nil {
				return err
			}
		}
	default:
		c.Mark, c.Message = Drifted, conditionVerdict(condition, m)
	}
	if kind, _, _ := strings.Cut(p.Resource, "."); c.Mark == Drifted && kind == helmReleaseKind {
		if failure := releaseFailure(obj); failure != "" {
			c.Failed, c.Message = true, c.Message+"; "+failure
		}
	}
	return nil
}

// FluxObject says whether a probe's resource is a Flux HelmRelease or
// Kustomization.
func FluxObject(resource string) bool {
	kind, group, _ := strings.Cut(resource, ".")
	return (kind == helmReleaseKind || kind == "Kustomization") && (group == "" || strings.HasSuffix(group, "toolkit.fluxcd.io"))
}

// Unreconciled opens the message of a Flux object whose condition is from a
// generation before its spec's last change (observedCurrent): a Rolling
// check, which the installation leaves on its own once Flux reconciles the
// object, so the watch reads it as not Ready yet, never as drift of a stage
// that reached a state.
const Unreconciled = Rolling + "Flux has not reconciled the last change of the spec yet: "

// observedCurrent marks rolling a Flux object whose condition m (at the
// expected status) is from an earlier generation than the object's: its
// spec changed, by a parent release's upgrade that rewrote it for one, and
// Flux has not reconciled the change yet, so the condition still speaks of
// the spec before it. The generation Flux observed is the lower of the
// condition's observedGeneration and status.observedGeneration; the read
// holds it against metadata.generation (Cluster.AtGeneration). An object
// that reports neither is left as it reads: Flux reports both once it has
// reconciled the object.
func (x *executor) observedCurrent(ctx context.Context, c *Check, p render.Probe, obj, m map[string]any) error {
	observed, ok := observedGeneration(obj, m)
	if !ok {
		return nil
	}
	current, err := x.cluster().AtGeneration(ctx, p.Namespace, p.Resource, p.Name, observed)
	if err != nil {
		return err
	}
	if !current {
		kind, _, _ := strings.Cut(p.Resource, ".")
		c.Mark, c.Message = Drifted, fmt.Sprintf("%s%s is from generation %d, before the %s's spec changed", Unreconciled, c.Message, observed, kind)
	}
	return nil
}

// observedGeneration is the generation of an object that its controller
// observed as condition m reports it: the lower of m's observedGeneration
// and status.observedGeneration, where the object reports either.
func observedGeneration(obj, m map[string]any) (int64, bool) {
	var out int64
	found := false
	for _, v := range []any{m["observedGeneration"], dig(obj, "status", "observedGeneration")} {
		g, ok := generationOf(v)
		if !ok {
			continue
		}
		if !found || g < out {
			out = g
		}
		found = true
	}
	return out, found
}

// generationOf is a generation as the read decodes it: a JSON number, or an
// integer where a fake builds the object.
func generationOf(v any) (int64, bool) {
	switch g := v.(type) {
	case float64:
		return int64(g), g == float64(int64(g))
	case int64:
		return g, true
	case int:
		return int64(g), true
	}
	return 0, false
}

// anyCondition marks the namespace's objects of the resource as defined when
// one of them has the condition at the expected status, naming those that do;
// otherwise drifted, naming each object with its verdict, or the namespace
// holding none.
func (x *executor) anyCondition(ctx context.Context, c *Check, p render.Probe) error {
	objs, err := x.cluster().List(ctx, p.Namespace, p.Resource, "", Readiness)
	if err != nil {
		return err
	}
	kind, _, _ := strings.Cut(p.Resource, ".")
	if len(objs) == 0 {
		c.Mark, c.Message = Drifted, "no "+kind+" in "+p.Namespace
		return nil
	}
	var met, verdicts []string
	for _, obj := range objs {
		m := conditionEntry(obj, p.Expect.Condition)
		got, _ := m["status"].(string)
		switch {
		case m == nil:
			verdicts = append(verdicts, nameOf(obj)+": no "+p.Expect.Condition+" condition")
		case got == p.Expect.ConditionStatus:
			met = append(met, nameOf(obj))
		default:
			verdicts = append(verdicts, nameOf(obj)+": "+conditionVerdict(p.Expect.Condition, m))
		}
	}
	if len(met) > 0 {
		c.Mark, c.Message = AsDefined, p.Expect.Condition+"="+p.Expect.ConditionStatus+" on "+strings.Join(met, ", ")
		return nil
	}
	c.Mark, c.Message = Drifted, strings.Join(verdicts, "; ")
	return nil
}

// noneNames marks the objects of the resource as defined when none holds the
// value at the path; otherwise drifted, naming each that does as
// <namespace>/<name>, with the HelmRelease that renders it where its Flux
// labels say.
func (x *executor) noneNames(ctx context.Context, c *Check, p render.Probe) error {
	objs, err := x.cluster().List(ctx, p.Namespace, p.Resource, "", Readiness)
	if err != nil {
		return err
	}
	kind, _, _ := strings.Cut(p.Resource, ".")
	path := strings.Split(p.Expect.Path, ".")
	var naming []string
	for _, obj := range objs {
		if got, _ := dig(obj, path...).(string); got != p.Expect.Value {
			continue
		}
		namespace, _ := dig(obj, "metadata", "namespace").(string)
		name := namespace + "/" + nameOf(obj)
		labels, _ := dig(obj, "metadata", "labels").(map[string]any)
		if release, _ := labels[fluxReleaseName].(string); release != "" {
			releaseNamespace, _ := labels[fluxReleaseNamespace].(string)
			name += " (HelmRelease " + releaseNamespace + "/" + release + ")"
		}
		naming = append(naming, name)
	}
	if len(naming) == 0 {
		c.Mark, c.Message = AsDefined, "no "+kind+" names "+p.Expect.Value
		return nil
	}
	sort.Strings(naming)
	c.Mark, c.Message = Drifted, kind+" naming "+p.Expect.Value+": "+strings.Join(naming, ", ")
	return nil
}

// The labels helm-controller puts on every object of a release: the
// HelmRelease's name and namespace.
const (
	fluxReleaseName      = "helm.toolkit.fluxcd.io/name"
	fluxReleaseNamespace = "helm.toolkit.fluxcd.io/namespace"
)

// helmReleaseKind is Flux's HelmRelease.
const helmReleaseKind = "HelmRelease"

// releaseFailure is Flux's verdict on a HelmRelease whose last release
// failed, as "<type>=<status> (<reason>): <message>": Stalled=True, the
// retries exhausted or a spec Flux cannot act on, or Released=False, the
// last install or upgrade failed — the one Helm gave up waiting on, rolled
// back or not. The release will not become Ready with what it has; "" for
// one in progress or waiting on a dependency or its chart, which may.
func releaseFailure(obj map[string]any) string {
	for _, verdict := range []struct{ condition, status string }{{"Stalled", "True"}, {"Released", "False"}} {
		m := conditionEntry(obj, verdict.condition)
		if got, _ := m["status"].(string); m == nil || got != verdict.status {
			continue
		}
		reason, _ := m["reason"].(string)
		message, _ := m["message"].(string)
		return fmt.Sprintf("%s=%s (%s): %s", verdict.condition, verdict.status, reason, firstLine(message))
	}
	return ""
}

// conditionVerdict is a condition off its expected status as
// "<type>=<status> (<reason>): <message>", the reason left out where the
// object gives none: the reason is the controller's word on why, e.g. a
// ModelConfig's ResolvedRefs=False (APIKeySecretNotFound).
func conditionVerdict(condition string, m map[string]any) string {
	status, _ := m["status"].(string)
	reason, _ := m["reason"].(string)
	message, _ := m["message"].(string)
	if reason == "" {
		return condition + "=" + status + ": " + message
	}
	return condition + "=" + status + " (" + reason + "): " + message
}

// present marks the object as existing, a Secret as carrying the keys, and
// an object with a status.state as reporting none the probe rules out.
func (x *executor) present(ctx context.Context, c *Check, p render.Probe) error {
	obj, err := x.cluster().Get(ctx, p.Namespace, p.Resource, p.Name, Readiness)
	if err != nil {
		return err
	}
	c.Mark, c.Message = AsDefined, "present"
	if p.Expect.NotState != "" {
		status, _ := obj["status"].(map[string]any)
		state, _ := status["state"].(string)
		switch state {
		case p.Expect.NotState:
			c.Mark, c.Message = Drifted, "state "+state
			if lastError, _ := status["lastError"].(string); lastError != "" {
				c.Message += ": " + firstLine(lastError)
			}
		case "":
			c.Message = "present, no state reported yet"
		default:
			c.Message = "present, state " + state
		}
	}
	if len(p.Expect.Keys) == 0 {
		return nil
	}
	data, _ := obj["data"].(map[string]any)
	var missing []string
	for _, k := range p.Expect.Keys {
		if _, ok := data[k]; !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		c.Mark, c.Message = Drifted, "missing keys "+strings.Join(missing, ", ")
	}
	return nil
}

// Rolling opens the message of a check that is red because the installation
// has not caught up with its record yet — an API the record enables and the
// apiserver does not serve before the control plane has rolled — and not
// because it is off its definition.
const Rolling = "rolling: "

// apiServed marks the API the probe names as served by the apiserver, found
// by discovery at any one of the versions the probe expects; served at none,
// the check reads rolling.
func (x *executor) apiServed(ctx context.Context, c *Check, p render.Probe) error {
	resource, group, _ := strings.Cut(p.Resource, ".")
	listed, err := x.cluster().APIResources(ctx, group)
	if err != nil {
		return err
	}
	for _, version := range p.Expect.Versions {
		if slices.Contains(listed, APIResource{Name: resource, Group: group, Version: version}) {
			c.Mark, c.Message = AsDefined, "served: "+group+"/"+version+" "+resource
			return nil
		}
	}
	c.Mark, c.Message = Drifted, Rolling+group+"/"+strings.Join(p.Expect.Versions, " or ")+" "+resource+" is not served yet"
	return nil
}

// podsRunning marks every pod the selector matches as Running.
func (x *executor) podsRunning(ctx context.Context, c *Check, p render.Probe) error {
	pods, err := x.cluster().List(ctx, p.Namespace, "Pod", p.Name, Readiness)
	if err != nil {
		return err
	}
	if len(pods) == 0 {
		c.Mark, c.Message = Drifted, "no pod matches "+p.Name
		return nil
	}
	var notRunning []string
	for _, pod := range pods {
		if phase, _ := dig(pod, "status", "phase").(string); phase != "Running" {
			notRunning = append(notRunning, nameOf(pod)+"="+phase)
		}
	}
	if len(notRunning) > 0 {
		c.Mark, c.Message = Drifted, strings.Join(notRunning, ", ")
		return nil
	}
	c.Mark, c.Message = AsDefined, fmt.Sprintf("%d pod(s) Running", len(pods))
	return nil
}

// secretLoaded marks every running container of the pods that read the
// Secret at start as started at or after the Secret's data last changed: the
// time of the managed-fields entry that owns the data, which a write of the
// same data leaves as it was and a change of the Secret's labels by the same
// manager moves too — so a check errs toward the container holding an older
// value, never the other way. The Secret's values are masked by the read and
// never looked at here. A container that is not running reads the Secret
// when it starts and is not counted.
func (x *executor) secretLoaded(ctx context.Context, c *Check, p render.Probe) error {
	secret, err := x.cluster().Get(ctx, p.Namespace, p.Resource, p.Name, Manifest)
	if err != nil {
		return err
	}
	changed, ok := dataChanged(secret)
	if !ok {
		c.Message = "no managed-fields entry of " + p.Resource + " " + p.Namespace + "/" + p.Name + " owns its data: when it changed is not known"
		return nil
	}
	pods, err := x.cluster().List(ctx, p.Namespace, "Pod", p.Expect.Pods, Readiness)
	if err != nil {
		return err
	}
	if len(pods) == 0 {
		c.Mark, c.Message = Drifted, "no pod matches "+p.Expect.Pods
		return nil
	}
	secretName := p.Resource + " " + p.Namespace + "/" + p.Name
	at := changed.UTC().Format(time.RFC3339)
	var running int
	var before []string
	for _, pod := range pods {
		started, ok := containerStarted(pod, p.Expect.Container)
		if !ok {
			continue
		}
		running++
		if started.Before(changed) {
			before = append(before, nameOf(pod)+" (at "+started.UTC().Format(time.RFC3339)+")")
		}
	}
	switch {
	case len(before) > 0:
		c.Mark, c.Message = Drifted, fmt.Sprintf("container %s of %s started before %s changed its data at %s: it holds the value from before", p.Expect.Container, strings.Join(before, ", "), secretName, at)
	case running == 0:
		c.Message = fmt.Sprintf("container %s runs in none of the %d pod(s) %s selects: it reads the Secret when it starts", p.Expect.Container, len(pods), p.Expect.Pods)
	default:
		c.Mark, c.Message = AsDefined, fmt.Sprintf("container %s of %d pod(s) started after %s changed its data at %s", p.Expect.Container, running, secretName, at)
	}
	return nil
}

// dataChanged is when an object's data last changed: the latest time of the
// managed-fields entries that own its data (or the stringData a Secret was
// written with).
func dataChanged(obj map[string]any) (time.Time, bool) {
	entries, _ := dig(obj, "metadata", "managedFields").([]any)
	var latest time.Time
	for _, e := range entries {
		entry, _ := e.(map[string]any)
		fields, _ := entry["fieldsV1"].(map[string]any)
		_, data := fields["f:data"]
		_, stringData := fields["f:stringData"]
		if !data && !stringData {
			continue
		}
		s, _ := entry["time"].(string)
		if t, err := time.Parse(time.RFC3339, s); err == nil && t.After(latest) {
			latest = t
		}
	}
	return latest, !latest.IsZero()
}

// containerStarted is when the pod's container of the name started, while
// it runs.
func containerStarted(pod map[string]any, container string) (time.Time, bool) {
	statuses, _ := dig(pod, "status", "containerStatuses").([]any)
	for _, s := range statuses {
		status, _ := s.(map[string]any)
		if status["name"] != container {
			continue
		}
		startedAt, _ := dig(status, "state", "running", "startedAt").(string)
		t, err := time.Parse(time.RFC3339, startedAt)
		return t, err == nil
	}
	return time.Time{}, false
}

// gitRepositoryResource is Flux's GitRepository, the source a Konfiguration renders from.
const gitRepositoryResource = "GitRepository.source.toolkit.fluxcd.io"

// sourceFollowSlack is how long past its interval a Konfiguration may still
// be on the previous revision without lagging: the operator requeues an
// interval after a reconcile ends, and renders every Konfiguration in turn.
const sourceFollowSlack = 30 * time.Second

// sourceFollowed marks a Konfiguration against the GitRepository its spec
// names: on the source's artifact it is as defined; a revision it attempted
// and failed to apply is drifted at once, Ready's message appended; behind
// for less than its reconciliation interval (and the slack) since the
// artifact changed, it reads rolling; behind for longer, it lags and is
// drifted. Where the artifact's time is not known, it is not marked.
func (x *executor) sourceFollowed(ctx context.Context, c *Check, p render.Probe, now time.Time) error {
	kfg, err := x.cluster().Get(ctx, p.Namespace, p.Resource, p.Name, Readiness)
	if err != nil {
		return err
	}
	name, _ := dig(kfg, "spec", "sources", "flux", "gitRepository", "name").(string)
	namespace, _ := dig(kfg, "spec", "sources", "flux", "gitRepository", "namespace").(string)
	if namespace == "" {
		namespace = p.Namespace
	}
	if name == "" {
		c.Mark, c.Message = Drifted, "names no Flux GitRepository source"
		return nil
	}
	repo, err := x.cluster().Get(ctx, namespace, gitRepositoryResource, name, Readiness)
	if err != nil {
		return err
	}
	source := "GitRepository " + namespace + "/" + name
	c.Source, _ = dig(repo, "spec", "url").(string)
	want := commitOf(dig(repo, "status", "artifact", "revision"))
	applied, _ := dig(kfg, "status", "lastAppliedRevision").(string)
	attempted, _ := dig(kfg, "status", "lastAttemptedRevision").(string)
	c.Revision = applied
	if want == "" {
		c.Mark, c.Message = Drifted, source+" has no artifact"
		return nil
	}
	if applied == want {
		c.Mark, c.Message = AsDefined, "applied "+source+"'s revision "+short(want)
		return nil
	}
	behind := fmt.Sprintf("applied %s, %s is at %s", short(applied), source, short(want))
	if attempted == want {
		_, message, _ := conditionOf(kfg, "Ready")
		c.Mark, c.Message = Drifted, behind+" and failed to apply it: "+firstLine(message)
		return nil
	}
	rawInterval, _ := dig(kfg, "spec", "reconciliation", "interval").(string)
	interval, err := time.ParseDuration(rawInterval)
	if err != nil {
		c.Message = behind + "; its reconciliation interval " + strconv.Quote(rawInterval) + " is not a duration"
		return nil
	}
	rawMoved, _ := dig(repo, "status", "artifact", "lastUpdateTime").(string)
	moved, err := time.Parse(time.RFC3339, rawMoved)
	if err != nil {
		c.Message = behind + "; when the source moved is not known"
		return nil
	}
	since := now.Sub(moved).Round(time.Second)
	behind += fmt.Sprintf(" since %s (%s ago)", moved.UTC().Format(time.RFC3339), since)
	if since <= interval+sourceFollowSlack {
		c.Mark, c.Message = Drifted, Rolling+behind+"; it reconciles every "+interval.String()
		return nil
	}
	c.Mark, c.Message = Drifted, behind+": past its "+interval.String()+" reconciliation interval"
	return nil
}

// commitOf is the commit of a Flux artifact revision ("main@sha1:<commit>").
func commitOf(revision any) string {
	s, _ := revision.(string)
	if i := strings.LastIndex(s, ":"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// short is a commit as git abbreviates it, 12 characters; "no revision"
// for none.
func short(commit string) string {
	if commit == "" {
		return "no revision"
	}
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}

// answer sends the anonymous request of the HTTP probe p (get) and holds the
// answer against the expectation, into c: not checked with ReasonUnreachable
// (ReasonPrivate on a private installation) naming the host and the transport's error as the detail when there was none.
func (pr *prober) answer(ctx context.Context, c *Check, p render.Probe) {
	r, err := pr.get(ctx, p.URL, p.Expect.DexConnectorStep)
	if err != nil {
		c.Mark, c.Message, c.Detail = NotChecked, pr.unreachable(p.URL), strings.TrimSpace(err.Error())
		return
	}
	c.Message = r.String()
	switch {
	case r.fault != "":
		c.Mark, c.Message = Drifted, fmt.Sprintf("%s: %s", r, r.fault)
	case p.Expect.Status != 0 && r.status != p.Expect.Status:
		c.Mark, c.Message = Drifted, fmt.Sprintf("%s, expected %d", r, p.Expect.Status)
	case len(p.Expect.Statuses) > 0 && !slices.Contains(p.Expect.Statuses, r.status):
		c.Mark, c.Message = Drifted, fmt.Sprintf("%s, expected one of %v", r, p.Expect.Statuses)
	case p.Expect.LocationContains != "" && !strings.Contains(r.location, p.Expect.LocationContains):
		c.Mark, c.Message = Drifted, fmt.Sprintf("%s, Location %q does not contain %q", r, r.location, p.Expect.LocationContains)
	case p.Expect.BodyContains != "" && !strings.Contains(string(r.body), p.Expect.BodyContains):
		c.Mark, c.Message = Drifted, fmt.Sprintf("%s, body does not contain %q", r, p.Expect.BodyContains)
	default:
		c.Mark = AsDefined
	}
}

// drift compares the live object with the render: the places the probe
// names, or a HelmRelease's whole user values against the values file.
func (x *executor) drift(ctx context.Context, c *Check, p render.Probe) ([]Difference, error) {
	if x.lv.values == nil {
		c.Mark, c.Message = NotChecked, ReasonNoValuesFile
		return nil, nil
	}
	if kind, _, _ := strings.Cut(p.Resource, "."); x.opts.Rollout && len(p.Expect.Compare) == 0 && kind == helmReleaseKind {
		// Set before the read: a check of the release's whole values carries
		// its history, empty when the read failed.
		c.Releases = []Release{}
	}
	obj, err := x.cluster().Get(ctx, p.Namespace, p.Resource, p.Name, Configuration)
	if err != nil {
		return nil, err
	}
	object := p.Resource + " " + p.Namespace + "/" + p.Name
	var diffs []Difference
	if len(p.Expect.Compare) == 0 {
		kind, _, _ := strings.Cut(p.Resource, ".")
		if kind != helmReleaseKind {
			c.Mark, c.Message = NotChecked, "the probe names no place of the object to compare"
			return nil, nil
		}
		if x.opts.Rollout {
			c.Releases, c.Created = releasesOf(obj), createdOf(obj)
		}
		live, composed, contents, err := x.helmReleaseValues(ctx, p.Namespace, obj)
		if err != nil {
			return nil, err
		}
		if x.opts.Rollout {
			c.CarriesValues = carriesValues(c.Releases, composed)
			c.FluxCheck = x.fluxCheck(ctx, p, obj, contents)
		}
		diffs = x.differences(object, "", x.lv.values, live)
		diffs = append(diffs, x.unrendered(object, "", live, diffs)...)
	}
	var absent []string
	for _, cmp := range p.Expect.Compare {
		rendered := subtree(x.lv.values, cmp.Rendered)
		if len(rendered) == 0 {
			// A place the render leaves to the shared template for these
			// inputs: nothing of the definition's to hold the live value against.
			absent = append(absent, cmp.Rendered)
			continue
		}
		liveValue, ok := resolve(obj, cmp.Live, cmp.Prefix)
		if !ok {
			if cmp.Exact && len(rendered) == 1 && rendered[""] == "[]" {
				continue
			}
			diffs = append(diffs, x.difference(object, cmp.Rendered, rendered[""], "", true))
			continue
		}
		flatLive := map[string]string{}
		flatten(liveValue, "", flatLive)
		for _, kept := range x.opts.Kept {
			if issuerSnapshot(kept) && cmp.Rendered == kept.List {
				digest, err := plan.ConfigurationDigest(liveValue)
				if err != nil {
					return nil, err
				}
				flatLive = map[string]string{"": digest}
			}
		}
		found := x.differences(object, cmp.Rendered, rendered, flatLive)
		if cmp.Exact {
			for path, value := range flatLive {
				if _, present := rendered[path]; !present {
					found = append(found, x.difference(object, join(cmp.Rendered, path), "", value, false))
				}
			}
		}
		diffs = append(diffs, found...)
		diffs = append(diffs, x.unrendered(object, cmp.Rendered, flatLive, found)...)
	}
	switch {
	case len(absent) == len(p.Expect.Compare) && len(absent) > 0:
		c.Mark, c.Message = NotChecked, "the render carries no value at "+strings.Join(absent, ", ")
	case len(diffs) == 0:
		c.Mark, c.Message = AsDefined, "equal to the render"
	default:
		c.Mark = fileMark(diffs, true, false)
		c.Message = fmt.Sprintf("%d difference(s)", len(diffs))
		if c.Mark == Planned {
			c.Message = fmt.Sprintf("%d planned change(s)", len(diffs))
		}
	}
	if len(absent) > 0 && c.Mark != NotChecked {
		c.Message += "; not rendered for these inputs: " + strings.Join(absent, ", ")
	}
	return diffs, nil
}

// differences are the rendered leaves under prefix the live leaves do not
// carry the same way; a live leaf the render does not name is not a
// difference (the shared template carries values the patch does not).
func (x *executor) differences(object, prefix string, rendered, live map[string]string) []Difference {
	var out []Difference
	for p, want := range rendered {
		if got, ok := live[p]; !ok || got != want {
			out = append(out, x.difference(object, join(prefix, p), want, got, !ok))
		}
	}
	return out
}

// difference is one place of the live object off the render at path: the
// input that drives the leaf, and the planned change it is — for a leaf the
// live object lacks (absent) under a key the capability's migrations name,
// as it is on the record; for one whose live value is what the action's
// commit left there (committedAs), out of date, where no input drives it or
// the inputs are the action's own (LiveOptions.OwnInputs).
func (x *executor) difference(object, path, rendered, current string, absent bool) Difference {
	d := Difference{Object: object, Path: path, Rendered: rendered, Current: current, Input: x.lv.driven[valuesKey+"#"+path], absent: absent}
	d.Planned = x.lv.plannedChange(&d)
	if d.Planned == "" && (d.Input == "" || x.opts.OwnInputs) && x.committedAs(d) {
		d.Planned, d.outOfDate = outOfDate(x.opts.CommittedBy), true
	}
	return d
}

// committedAs says whether the live value of difference d is what the
// action's commit left at its leaf (liveRender.committed): for a leaf the
// live object lacks, nothing at it or beneath it; else the same value
// (WrittenAs). False where no commit was read.
func (x *executor) committedAs(d Difference) bool {
	committed := x.lv.committed
	switch {
	case committed == nil:
		return false
	case d.absent:
		_, wrote := committed[d.Path]
		return !wrote && !under(committed, d.Path)
	}
	return WrittenAs(x.opts.Definition.Name, committed, d)
}

// unrendered are the leaves the action's commit left under prefix that the
// render no longer carries — the old leaf of a key the render renamed, one
// it dropped — where live (the live leaves under prefix, by their path below
// it) does not hold them as the commit left them: drift, the commit being
// the measure. An empty mapping the commit left is held by the entries
// another values source merges under it, as Helm merges mappings. Asked
// only with the action's own inputs (LiveOptions.OwnInputs), once one of
// found reads out of date: handed over, the inputs may leave a leaf out by
// a choice of their own, and the render alone is the measure otherwise.
func (x *executor) unrendered(object, prefix string, live map[string]string, found []Difference) []Difference {
	if !x.opts.OwnInputs || !slices.ContainsFunc(found, func(d Difference) bool { return d.outOfDate }) {
		return nil
	}
	committed, rendered := x.lv.committed, x.lv.values
	if prefix != "" {
		committed, rendered = subtree(committed, prefix), subtree(rendered, prefix)
	}
	var out []Difference
	for p, want := range committed {
		if _, ok := rendered[p]; ok || want == "{}" && under(live, p) {
			continue
		}
		if got, ok := live[p]; !ok || got != want {
			out = append(out, Difference{Object: object, Path: join(prefix, p), Committed: want, Current: got, absent: !ok})
		}
	}
	return out
}

// outOfDate is the reason of a live value that is what action's commit left
// on record while this manager renders the leaf otherwise: the installation
// runs the commit, and the render changed after it. A planned change, never
// drift — the action's commit did not cause it; a reconcile with this
// manager applies the current render.
func outOfDate(action string) string {
	return "Out of date: the installation runs what action " + action + " committed, and this manager renders it otherwise since; reconcile again to apply the current render"
}

// WrittenAs says whether the live value of difference d is the one a commit
// wrote at its path (written, the leaves of the capability's values file the
// commit left, ValuesLeaves): none for a leaf the commit did not write, the
// same value otherwise — the same set of entries for a list the plan merges
// as a comma-joined set.
func WrittenAs(capability string, written map[string]string, d Difference) bool {
	value, ok := written[d.Path]
	switch {
	case !ok:
		return d.Current == ""
	case value == d.Current:
		return true
	case plan.JoinedList(ValuesSuffix(capability), d.Path):
		want, got := plan.SplitJoined(value), plan.SplitJoined(d.Current)
		slices.Sort(want)
		slices.Sort(got)
		return slices.Equal(want, got)
	}
	return false
}

// helmReleaseValues are the user values a HelmRelease reads: its valuesFrom
// ConfigMaps in order, then spec.values on top, flattened; and those values
// composed as helm-controller composes them for its release
// (fluxcd/pkg/chartutil ChartValuesFromReferences), nil where a source is one
// this read does not compose: a Secret, a targetPath, a missing key that is
// not optional; and the digest of each ConfigMap's data, by "ConfigMap/name".
func (x *executor) helmReleaseValues(ctx context.Context, namespace string, hr map[string]any) (map[string]string, common.Values, map[string]string, error) {
	merged := map[string]any{}
	composed := common.Values{}
	contents := map[string]string{}
	sources, _ := dig(hr, "spec", "valuesFrom").([]any)
	for _, s := range sources {
		src, _ := s.(map[string]any)
		if kind, _ := src["kind"].(string); kind != configMapKind {
			composed = nil
			continue
		}
		name, _ := src["name"].(string)
		key, _ := src["valuesKey"].(string)
		if key == "" {
			key = "values.yaml"
		}
		cm, err := x.cluster().Get(ctx, namespace, configMapKind, name, Configuration)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("valuesFrom ConfigMap %s: %w", name, err)
		}
		if digest, err := plan.ConfigurationDigest(dig(cm, "data")); err == nil {
			contents["ConfigMap/"+name] = digest
		}
		raw, present := dig(cm, "data", key).(string)
		var doc map[string]any
		if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
			return nil, nil, nil, fmt.Errorf("valuesFrom ConfigMap %s key %s: %w", name, key, err)
		}
		deepMerge(merged, doc)
		composed = composeValues(composed, src, raw, present)
	}
	inline, _ := dig(hr, "spec", "values").(map[string]any)
	if inline != nil {
		deepMerge(merged, inline)
	}
	if composed != nil {
		composed = chartutil.MergeMaps(composed, inline)
	}
	out := map[string]string{}
	flatten(merged, "", out)
	for _, kept := range x.opts.Kept {
		if !issuerSnapshot(kept) {
			continue
		}
		clearSubtree(out, kept.List)
		value := dig(merged, strings.Split(kept.List, ".")...)
		if value == nil {
			continue
		}
		digest, err := plan.ConfigurationDigest(value)
		if err != nil {
			return nil, nil, nil, err
		}
		out[kept.List] = digest
	}
	return out, composed, contents, nil
}

// composeValues lays one valuesFrom ConfigMap source (src, its data raw,
// present when the key is there) over composed as helm-controller does: read
// with Helm's ReadValues and merged with chartutil.MergeMaps; an optional
// source without the key is skipped. Nil once a source is one this read does
// not compose the same way: a targetPath, a missing key that is not optional,
// data Helm does not read.
func composeValues(composed common.Values, src map[string]any, raw string, present bool) common.Values {
	if composed == nil {
		return nil
	}
	if path, _ := src["targetPath"].(string); path != "" {
		return nil
	}
	if !present {
		if optional, _ := src["optional"].(bool); optional {
			return composed
		}
		return nil
	}
	values, err := common.ReadValues([]byte(raw))
	if err != nil {
		return nil
	}
	return chartutil.MergeMaps(composed, values)
}

// fluxCheck reads helm-controller's last check of HelmRelease p (obj as
// read for its values, whose ConfigMaps held data of digests contents): the
// versions of its valuesFrom sources, the HelmRelease whole, the versions
// again. Nil where a read fails or is refused, a source changed between the
// reads, or a ConfigMap holds other data than the values were read from:
// such a read proves nothing.
func (x *executor) fluxCheck(ctx context.Context, p render.Probe, obj map[string]any, contents map[string]string) *FluxCheck {
	refs, _ := dig(obj, "spec", "valuesFrom").([]any)
	before, data, ok := x.sourceVersions(ctx, p.Namespace, refs)
	if !ok {
		return nil
	}
	for source, digest := range contents {
		if data[source] != digest {
			return nil
		}
	}
	hr, err := x.cluster().Get(ctx, p.Namespace, p.Resource, p.Name, Manifest)
	if err != nil {
		return nil
	}
	after, _, ok := x.sourceVersions(ctx, p.Namespace, refs)
	if !ok || !maps.Equal(before, after) {
		return nil
	}
	return fluxCheckOf(hr, joinVersions(before))
}

// sourceVersions are the resourceVersions of the valuesFrom sources refs, by
// "kind/name", "-" for one the installation does not have, and the digest of
// each ConfigMap's data; false where a read fails or a source is of a kind
// helm-controller does not read. The sources are read whole (Manifest): the
// kubernetes tool keeps the resourceVersion in no other shape, and masks a
// Secret's values in every one.
func (x *executor) sourceVersions(ctx context.Context, namespace string, refs []any) (map[string]string, map[string]string, bool) {
	versions, data := map[string]string{}, map[string]string{}
	for _, r := range refs {
		ref, _ := r.(map[string]any)
		kind, _ := ref["kind"].(string)
		name, _ := ref["name"].(string)
		if kind != configMapKind && kind != "Secret" {
			return nil, nil, false
		}
		obj, err := x.cluster().Get(ctx, namespace, kind, name, Manifest)
		switch {
		case errors.Is(err, ErrNotFound):
			versions[kind+"/"+name] = "-"
			continue
		case err != nil:
			return nil, nil, false
		}
		version, _ := dig(obj, "metadata", "resourceVersion").(string)
		if version == "" {
			return nil, nil, false
		}
		versions[kind+"/"+name] = version
		if kind == configMapKind {
			digest, err := plan.ConfigurationDigest(dig(obj, "data"))
			if err != nil {
				return nil, nil, false
			}
			data[kind+"/"+name] = digest
		}
	}
	return versions, data, true
}

// joinVersions is versions as FluxCheck.Sources: "kind/name=version" sorted,
// joined by commas.
func joinVersions(versions map[string]string) string {
	out := make([]string, 0, len(versions))
	for _, source := range slices.Sorted(maps.Keys(versions)) {
		out = append(out, source+"="+versions[source])
	}
	return strings.Join(out, ",")
}

// configMapKind is the kind of a ConfigMap, a valuesFrom source.
const configMapKind = "ConfigMap"

// helmControllerManager is the field manager helm-controller writes a
// HelmRelease's status as.
const helmControllerManager = "helm-controller"

// fluxCheckOf reads helm-controller's last check from HelmRelease hr, read
// whole, its valuesFrom sources at sources.
func fluxCheckOf(hr map[string]any, sources string) *FluxCheck {
	fc := &FluxCheck{Sources: sources}
	fc.Generation, _ = generationOf(dig(hr, "metadata", "generation"))
	status, _ := hr["status"].(map[string]any)
	rest := maps.Clone(status)
	delete(rest, "lastAttemptedConfigDigest")
	if digest, err := plan.ConfigurationDigest(rest); err == nil {
		fc.Status = digest
	}
	fields, _ := dig(hr, "metadata", "managedFields").([]any)
	for _, f := range fields {
		entry, _ := f.(map[string]any)
		manager, _ := entry["manager"].(string)
		subresource, _ := entry["subresource"].(string)
		at, _ := entry["time"].(string)
		if manager == helmControllerManager && subresource == "status" && at > fc.Written {
			fc.Written = at
		}
	}
	_, _, fc.Checking = conditionOf(hr, "Reconciling")
	suspended, _ := dig(hr, "spec", "suspend").(bool)
	if ready := conditionEntry(hr, "Ready"); ready != nil && !suspended {
		status, _ := ready["status"].(string)
		observed, ok := observedGeneration(hr, ready)
		fc.Settled = status == "True" && ok && observed == fc.Generation
	}
	attempted, _ := dig(hr, "status", "lastAttemptedConfigDigest").(string)
	releases := releasesOf(hr)
	fc.InSync = attempted != "" && len(releases) > 0 && releases[0].Status == releaseDeployed && releases[0].ConfigDigest == attempted
	return fc
}

// releaseDeployed is the status of the Helm release that runs.
const releaseDeployed = "deployed"

// carriesValues says the newest release of releases was deployed with
// composed, the values the HelmRelease reads now: helm-controller's
// VerifyRelease test against the release's configDigest. False without the
// composed values or a deployed newest release.
func carriesValues(releases []Release, composed common.Values) bool {
	if composed == nil || len(releases) == 0 {
		return false
	}
	newest := releases[0]
	if newest.Status != releaseDeployed || newest.ConfigDigest == "" {
		return false
	}
	return chartutil.VerifyValues(digest.Digest(newest.ConfigDigest), composed)
}

// deepMerge puts over into base, maps merged key by key, everything else replaced.
func deepMerge(base, over map[string]any) {
	for k, v := range over {
		if ov, ok := v.(map[string]any); ok {
			if bv, ok := base[k].(map[string]any); ok {
				deepMerge(bv, ov)
				continue
			}
		}
		base[k] = v
	}
}

// subtree is the flat leaves under path, keyed relative to it ("" for the
// leaf at path itself).
func subtree(flat map[string]string, path string) map[string]string {
	out := map[string]string{}
	for p, v := range flat {
		switch {
		case p == path:
			out[""] = v
		case strings.HasPrefix(p, path+"."):
			out[p[len(path)+1:]] = v
		case strings.HasPrefix(p, path+"["):
			out[p[len(path):]] = v
		}
	}
	return out
}

func join(prefix, p string) string {
	switch {
	case prefix == "":
		return p
	case p == "":
		return prefix
	case strings.HasPrefix(p, "["):
		return prefix + p
	}
	return prefix + "." + p
}

// resolve walks a dotted path in a live object. A key that contains dots
// (data["config.yaml"]) is matched greedily; [n] indexes a list; "field:path"
// crosses into a YAML document stored in the string field; a final [args]
// picks the list element that starts with prefix and strips the prefix.
func resolve(obj any, path, prefix string) (any, bool) {
	outer, inner, crosses := strings.Cut(path, ":")
	v, ok := walk(obj, outer, prefix)
	if !ok || !crosses {
		return v, ok
	}
	s, ok := v.(string)
	if !ok {
		return nil, false
	}
	var doc any
	if err := yaml.Unmarshal([]byte(s), &doc); err != nil {
		return nil, false
	}
	return walk(doc, inner, prefix)
}

func walk(v any, path, prefix string) (any, bool) {
	segs := strings.Split(path, ".")
	for len(segs) > 0 {
		seg, index, isList := strings.Cut(segs[0], "[")
		if isList {
			index = strings.TrimSuffix(index, "]")
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		// Greedy: the longest run of segments that is one key.
		n := 0
		for k := len(segs); k >= 1; k-- {
			key := strings.Join(segs[:k], ".")
			if k == 1 {
				key = seg
			}
			if _, ok := m[key]; ok {
				v, n = m[key], k
				break
			}
		}
		if n == 0 {
			return nil, false
		}
		segs = segs[n:]
		if !isList {
			continue
		}
		list, ok := v.([]any)
		if !ok {
			return nil, false
		}
		if index == "args" {
			for _, e := range list {
				if s, ok := e.(string); ok && strings.HasPrefix(s, prefix) {
					v = strings.TrimPrefix(s, prefix)
					return v, true
				}
			}
			return nil, false
		}
		i, err := strconv.Atoi(index)
		if err != nil || i < 0 || i >= len(list) {
			return nil, false
		}
		v = list[i]
	}
	return v, true
}

// conditionOf is the object's condition of that type: status, message, found.
func conditionOf(obj map[string]any, condition string) (string, string, bool) {
	m := conditionEntry(obj, condition)
	if m == nil {
		return "", "", false
	}
	status, _ := m["status"].(string)
	message, _ := m["message"].(string)
	return status, message, true
}

// conditionEntry is the object's condition of that type as it reads; nil
// where the object carries none.
func conditionEntry(obj map[string]any, condition string) map[string]any {
	conditions, _ := dig(obj, "status", "conditions").([]any)
	for _, c := range conditions {
		m, _ := c.(map[string]any)
		if t, _ := m["type"].(string); t == condition {
			return m
		}
	}
	return nil
}

// revisionOf is the revision a Flux object reports: a Kustomization's
// lastAppliedRevision (its source, "main@sha1:…"), a HelmRelease's attempted
// chart version, else its newest history entry's; "" for anything else.
func revisionOf(obj map[string]any) string {
	for _, key := range []string{"lastAppliedRevision", "lastAttemptedRevision"} {
		if rev, _ := dig(obj, "status", key).(string); rev != "" {
			return rev
		}
	}
	if history, _ := dig(obj, "status", "history").([]any); len(history) > 0 {
		if rev, _ := dig(history[0], "chartVersion").(string); rev != "" {
			return rev
		}
	}
	return ""
}

// releasesOf is a HelmRelease's status.history, newest first by the Helm
// release's version (Flux keeps it so; the order is not relied on): an
// entry without a version is left out, a lastDeployed that is no RFC 3339
// time is left unset.
func releasesOf(obj map[string]any) []Release {
	history, _ := dig(obj, "status", "history").([]any)
	out := make([]Release, 0, len(history))
	for _, h := range history {
		entry, _ := h.(map[string]any)
		version, ok := entry["version"].(float64)
		if !ok {
			continue
		}
		r := Release{Version: int(version)}
		r.Status, _ = entry["status"].(string)
		r.ConfigDigest, _ = entry["configDigest"].(string)
		if s, _ := entry["lastDeployed"].(string); s != "" {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				r.Deployed = &t
			}
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Version > out[j].Version })
	return out
}

// createdOf is an object's metadata.creationTimestamp; nil when it carries
// none or no RFC 3339 time.
func createdOf(obj map[string]any) *time.Time {
	s, _ := dig(obj, "metadata", "creationTimestamp").(string)
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil
	}
	return &t
}

func nameOf(obj map[string]any) string {
	name, _ := dig(obj, "metadata", "name").(string)
	return name
}

// dig walks nested maps.
func dig(v any, path ...string) any {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}
