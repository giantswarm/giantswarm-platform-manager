package tools

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	tooldescmcpgo "github.com/giantswarm/mcp-toolkit/tooldesc/mcpgo"
	urlelicitationmcpgo "github.com/giantswarm/mcp-toolkit/urlelicitation/mcpgo"
	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/giantswarm/giantswarm-platform-manager/definitions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/actions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/identity"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/verify"
	"github.com/giantswarm/giantswarm-platform-manager/render"
	"github.com/giantswarm/giantswarm-platform-manager/render/agentplatform"
)

// conditionTrue is a condition's status when it holds; conditionUnknown the
// status the watch puts on a Flux object whose condition is from before the
// last change of its spec (verify.Unreconciled): what it says of the spec Flux
// has not reconciled yet is not known.
const (
	conditionTrue    = "True"
	conditionUnknown = "Unknown"
)

// ToolWatchAction is the second live tool: the rollout watch of an
// action, as the person calling. The manager holds no token beyond a call, so
// the watch is a call — from the portal's page, platformctl, an agent — not
// a loop: it reads the Flux objects of the installation rolling out through
// muster with the caller's token, and once every one is Ready — or one
// reports its release failed — runs the probes and decides the stage's
// state.
const ToolWatchAction = "watch_action"

// WatchResult is watch_action's answer: the picture of the stage watched,
// the state it is in after this call, and what follows.
type WatchResult struct {
	Message string          `json:"message"`
	Action  *actions.Action `json:"action,omitempty"`
	// Installation is the stage this call watched; State its state after it.
	Installation string `json:"installation,omitempty"`
	State        string `json:"state,omitempty"`
	// Objects is the rollout picture: the Flux objects the render names on
	// the installation, each with its Ready condition and revision; Ready
	// says whether every one is Ready.
	Objects []actions.RolloutObject `json:"objects"`
	Ready   bool                    `json:"ready"`
	// Verify is the live verify with the anonymous probes: the picture the
	// decision was made from.
	Verify *verify.Result `json:"verify,omitempty"`
	// Red names the dimensions that decided failed or waiting for the customer.
	Red []string `json:"red,omitempty"`
	// Planned names the live dimensions whose only differences are planned
	// changes, with the reasons: leaves a definition released after the
	// action's commit renders and the migration list names — the next
	// reconcile's business, never red.
	Planned []string `json:"planned,omitempty"`
	// Private says up front that the installation is private and the manager
	// reaches none of the endpoints it probed, and which checks run through
	// the caller's muster session instead; empty otherwise.
	Private string `json:"private,omitempty"`
	// NotRead names every read this call could not make, by cause, with the
	// checks it left unread and what makes them work: the muster server to
	// sign in to, the host the manager got no answer from.
	NotRead []NotRead `json:"notRead,omitempty"`
	// Report is the text this call posted into the review's thread, when the
	// stage reached a state; Message says when it could not be posted.
	Report string `json:"report,omitempty"`
	Next   string `json:"next,omitempty"`
}

func (t *Tools) registerWatchTool(s *mcpserver.MCPServer) {
	s.AddTool(mcp.NewTool(ToolWatchAction,
		tooldescmcpgo.Describe("Follow a merged action's rollout on the installation, as you. Call again while it is rolling out.",
			"Reads Flux readiness through muster as you, runs probes and reports to the review thread. Stages reach enabled, waiting for the customer, or failed with the red probe named. Re-read failures after fixing them. Unread checks name their fix. The actor uses "+ToolMergeAction+" to advance past enabled stages or customer model waits. Watch merged stages before re-reading waits. A reverted action is withdrawn by its actor with "+ToolDenyAction+". Anyone signed in may watch."),
		mcp.WithIdempotentHintAnnotation(true), mcp.WithDestructiveHintAnnotation(false),
		mcp.WithString(ArgAction, mcp.Required(), mcp.Description("The Action's name.")),
	), t.relayURLElicitations(t.watchActionLive))
}

func (t *Tools) watchActionLive(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return result(t.watch(ctx, req.GetArguments()))
}

// watchable are the action states the watch takes: rolling out to carry on,
// waiting for the customer and enabled to re-read, failed to re-read a
// stage that failed on a probe (probeRed).
var watchable = []string{actions.StateRollingOut, actions.StateWaitingForCustomer, actions.StateEnabled, actions.StateFailed}

// probeRed opens the message of a stage that failed on a red probe — the
// one failure the watch re-reads: a transient red, an operator's fix, a
// probe an older manager misjudged. A merge refused, a head moved, a pull
// request closed unmerged or a commit that failed is over for good.
const probeRed = "a probe is red: "

// failedOnProbe says whether a stage failed on a red probe.
func failedOnProbe(st actions.InstallationRollout) bool {
	return st.State == actions.StateFailed && strings.HasPrefix(st.Message, probeRed)
}

func (t *Tools) watch(ctx context.Context, args map[string]any) (any, error) {
	token, id, err := t.forwarded(ctx, ToolWatchAction)
	if err != nil {
		return nil, err
	}
	if t.d.Actions == nil {
		return nil, fmt.Errorf("%s: the manager runs without the Action records (no in-cluster ServiceAccount); get_info reports actions.configured", ToolWatchAction)
	}
	name, _ := args[ArgAction].(string)
	if name = strings.TrimSpace(name); name == "" {
		return nil, fmt.Errorf("%s needs %s", ToolWatchAction, ArgAction)
	}
	start := time.Now()
	a, err := t.d.Actions.Get(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ToolWatchAction, err)
	}
	var note string
	if a, note = t.resyncBeforeWatch(ctx, a); note != "" {
		t.d.Log.Info("action_resync_skipped", identity.LogAttr(ctx), "action", a.Name, "note", note)
	}
	if a.Spec.Kind == actions.KindDisable {
		return watchDisable(a, note)
	}
	if a.Status.State == actions.StateReverted {
		return nil, fmt.Errorf("%s: action %s is reverted (%s) — the watch reads no stage whose pull requests left the default branch; its actor (%s) withdraws it with %s and the reason%s", ToolWatchAction, a.Name, resultMessage(a), a.Spec.Actor.Login, ToolDenyAction, noteClause(note))
	}
	if !slices.Contains(watchable, a.Status.State) {
		return nil, fmt.Errorf("%s: action %s is %s%s — the watch follows an action rolling out and re-reads one waiting for the customer, enabled or failed on a probe%s", ToolWatchAction, a.Name, a.Status.State, decidedBy(a), noteClause(note))
	}
	def, ok := installations.FindCapability(a.Spec.Capability)
	if !ok {
		return nil, fmt.Errorf("%s: action %s names capability %q, which is not a definition of this version", ToolWatchAction, a.Name, a.Spec.Capability)
	}
	status := a.Status
	status.PullRequests = slices.Clone(status.PullRequests)
	status.Rollout = stagesOf(a)
	i, why := watchedStage(a, status.Rollout)
	if i < 0 {
		return nil, fmt.Errorf("%s: %s%s", ToolWatchAction, why, noteClause(note))
	}
	// Healthy objects on the previous values read as defined: whether the
	// stage's pull requests are still on the default branch is read first.
	if out, err := t.watchReverts(ctx, a, &status, i); out != nil || err != nil {
		if out != nil && note != "" {
			out.Message += " " + note
		}
		return out, err
	}
	st := &status.Rollout.Installations[i]
	def = stageDef(a, st.Name, def)
	if err := t.snapshotIssuers(ctx, a, &status, def, st.Name); err != nil {
		return nil, fmt.Errorf("%s: read the committed issuer configuration for %s: %w; nothing is decided", ToolWatchAction, st.Name, err)
	}
	current := *a
	current.Status = status
	inputs := a.InputsOnRecord(st.Name)
	if inputs == nil {
		return nil, fmt.Errorf("%s: action %s holds no inputs on record for %s: nothing to render its probes from", ToolWatchAction, a.Name, st.Name)
	}
	cluster, err := t.d.Live.Cluster(ctx, token, id, st.Name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ToolWatchAction, err)
	}
	opts := verify.LiveOptions{Definition: def, Installation: st.Name, State: settledState(st.State),
		Inputs: verify.Inputs{Source: "action " + a.Name, Values: inputs, Typed: a.Spec.Inputs}, Kept: current.KeptOnRecord(st.Name), Cluster: cluster, Probes: t.d.Probes, Person: id.String(), AnonymousProbes: true, Rollout: true, BrowseOnly: agentplatform.BrowseOnly(st.Name), Log: t.d.Log}
	liveRecord(&opts, *a, st.Name)
	if err := t.readCommitted(ctx, ToolWatchAction, &opts, a, status, st.Name, true); err != nil {
		return nil, fmt.Errorf("%s: what the merges of %s left on record for %s could not be read as you: %w; nothing is decided — call again", ToolWatchAction, a.Name, st.Name, err)
	}
	res := verify.CompareLive(ctx, opts)
	if err := urlelicitationmcpgo.PendingInput(ctx); err != nil {
		return nil, err
	}
	res.Caller = id.String()
	prev := st.State
	// The releases that ran at the merges, as this read saw them, go on
	// record however the call ends: Flux drops them from the history once a
	// later release succeeds after the next one.
	recorded := len(st.Baselines)
	if prev == actions.StateRollingOut || prev == actions.StateFailed {
		recordBaselines(a, status, st, liveChecks(res))
	}
	// A refused render reads no Flux object and no probe: nothing moves the
	// stage, and its message says why.
	if res.Refused != "" {
		return t.watchRefused(ctx, a, status, i, res, note)
	}
	objects, ready, failed := rolloutObjects(res)
	// Every object Ready is not yet the merged change: a stage that has not
	// reached a state reads the proof that the installation runs it.
	var waits []rolloutWait
	if ready && !failed && (prev == actions.StateRollingOut || prev == actions.StateFailed) {
		if waits, err = t.rolloutWaits(ctx, def, a, &status, st, res); err != nil {
			err = fmt.Errorf("%s: whether %s runs the merged revision could not be read as you: %w; nothing is decided — call again", ToolWatchAction, st.Name, err)
			if len(st.Baselines) > recorded {
				if _, err2 := t.d.Actions.UpdateStatus(ctx, a, status); err2 != nil {
					err = fmt.Errorf("%w; and the action could not record the releases that ran at the merges: %v", err, err2)
				}
			}
			return nil, err
		}
	}
	late := overdue(waits, lastMerge(a, status, st.Name))
	st.Objects, st.WatchedAt, st.WatchedBy = objects, now(), id.String()
	status.Probes = mergeProbes(status.Probes, st.Name, probesOf(st.Name, res))
	server := t.d.Live.KubernetesServer(st.Name)
	out := WatchResult{Installation: st.Name, Objects: objects, Ready: ready, Verify: &res, Planned: plannedDimensions(res), NotRead: notRead(res, server)}
	out.Private = privateNote(st.Name, inputs, out.NotRead, res, server)
	if prev == actions.StateRollingOut && !failed && (!ready || (len(waits) > 0 && !late)) {
		st.Message = rolloutMessage(objects, waits)
		applyStage(&status, i, prev)
		out.Next = "call " + ToolWatchAction + " again once Flux has reconciled the installation; nothing is hurried"
		switch {
		case readWait(waits):
			out.Next = fmt.Sprintf("call %s again once Flux has applied the merge; a stage that does not run it %s after its last merge fails on it", ToolWatchAction, rolloutBound)
		case len(waits) > 0:
			out.Next = "call " + ToolWatchAction + " again as someone who may read what the stage's message names: what you may not read is not checked, and the stage waits for it"
		}
		if status.State == actions.StateFailed {
			out.Next = nextAfter(a, status, i)
		}
	} else {
		state, message, red := decideStage(prev, res)
		if len(waits) > 0 && (state == actions.StateEnabled || state == actions.StateWaitingForCustomer) {
			state, message, red = actions.StateFailed, notRunning(waits, late), waitLines(waits)
		}
		out.Red = red
		recovered := ""
		if state != prev {
			st.ReportedAt = nil
			if prev == actions.StateFailed {
				recovered = withoutRefusal(st.Message)
			}
		}
		st.State, st.Message = state, message
		applyStage(&status, i, prev)
		t.tellApplied(ctx, a, &status, i)
		if st.ReportedAt == nil {
			open, done := customerActions(def, inputs, res)
			out.Report = t.report(a, status, i, res, waits, open, done, recovered, out.Private, out.NotRead)
			if told := t.postResult(ctx, a, out.Report); told == "" {
				st.ReportedAt = now()
			} else {
				note = strings.TrimSpace(note + " " + told)
			}
		}
		out.Next = nextAfter(a, status, i)
	}
	a, err = t.d.Actions.UpdateStatus(ctx, a, status)
	if err != nil {
		return nil, fmt.Errorf("%s: %s is %s and the action could not record it: %w", ToolWatchAction, st.Name, st.State, err)
	}
	out.Action, out.State = a, st.State
	t.d.Log.Info("action_watch", identity.LogAttr(ctx), "action", a.Name, "installation", st.Name, "ready", ready, "state", st.State, "actionState", a.Status.State, "red", len(out.Red), "reported", st.ReportedAt != nil, "duration_ms", time.Since(start).Milliseconds())
	out.Message = fmt.Sprintf("%s is %s (action %s, %s): %s.", st.Name, st.State, a.Name, a.Status.State, st.Message)
	if out.Private != "" {
		out.Message = out.Private + " " + out.Message
	}
	if len(out.NotRead) > 0 {
		out.Message += " " + notReadClause(out.NotRead)
	}
	if note != "" {
		out.Message += " " + note
	}
	return out, nil
}

// renderRefused opens the clause a stage's message carries once this
// manager's render refused the stage's inputs on record: the read read
// nothing, and the stage stays where the message before it says. The next
// read that renders writes the message anew.
const renderRefused = "; not read since: this manager's render refuses the inputs on record: "

// noteRefused keeps st's message — why the stage is where it is — and says
// after it, once, that the last read was refused and why.
func noteRefused(st *actions.InstallationRollout, refused string) {
	message := withoutRefusal(st.Message) + renderRefused + refused
	st.Message = strings.TrimPrefix(message, "; ")
}

// withoutRefusal is a stage's message without noteRefused's clause.
func withoutRefusal(message string) string {
	before, _, _ := strings.Cut(message, strings.TrimPrefix(renderRefused, "; "))
	return strings.TrimSuffix(before, "; ")
}

// watchRefused is the watch of stage i when the render refuses its inputs on
// record: the refusal goes on the stage's message, the stage's state, its
// objects and the probes on record stay as the last read left them, and the
// Action is the answer, as for every outcome the watch records.
func (t *Tools) watchRefused(ctx context.Context, a *actions.Action, status actions.Status, i int, res verify.Result, note string) (any, error) {
	st := &status.Rollout.Installations[i]
	noteRefused(st, res.Refused)
	st.WatchedAt, st.WatchedBy = now(), res.Caller
	a, err := t.d.Actions.UpdateStatus(ctx, a, status)
	if err != nil {
		return nil, fmt.Errorf("%s: this manager's render refuses the inputs on record for %s (%s), and the action could not record it: %w", ToolWatchAction, st.Name, res.Refused, err)
	}
	t.d.Log.Info("action_watch_refused", identity.LogAttr(ctx), "action", a.Name, "installation", st.Name, "state", st.State, "actionState", a.Status.State)
	out := WatchResult{Action: a, Installation: st.Name, State: st.State, Objects: []actions.RolloutObject{}, Verify: &res,
		Next: "nothing moves the stage while this manager's render refuses its inputs on record; the refusal names what the render asks for, and " + ToolReconcileCapability + "'s dry run shows the inputs it renders now"}
	out.Message = fmt.Sprintf("%s stays %s (action %s, %s): this manager's render refuses the inputs on record, so nothing was read: %s.", st.Name, st.State, a.Name, a.Status.State, res.Refused)
	if note != "" {
		out.Message += " " + note
	}
	return out, nil
}

// watchDisable is the watch of a disable: nothing rolls out — the fleet's
// Kustomization does not prune — so the record the resync just read is the
// answer: disabled once the marker is gone from the default branch, with the
// objects a person deletes; else what the action still waits for.
func watchDisable(a *actions.Action, note string) (any, error) {
	installation := ""
	if len(a.Spec.Installations) > 0 {
		installation = a.Spec.Installations[0]
	}
	if a.Status.State != actions.StateDisabled {
		return nil, fmt.Errorf("%s: action %s disables %s on %s and is %s%s — a disable rolls nothing out: once its pull requests are merged (%s) the read after finds the marker gone from the default branch and the action disabled%s", ToolWatchAction, a.Name, a.Spec.Capability, installation, a.Status.State, decidedBy(a), ToolMergeAction, noteClause(note))
	}
	out := WatchResult{Action: a, Installation: installation, State: a.Status.State, Objects: []actions.RolloutObject{}, Message: fmt.Sprintf("%s is disabled (action %s): %s.", installation, a.Name, resultMessage(a))}
	if len(a.Status.Orphans) > 0 {
		names := make([]string, 0, len(a.Status.Orphans))
		for _, o := range a.Status.Orphans {
			names = append(names, o.Kind+" "+objectName(o.Namespace, o.Name))
		}
		out.Next = "delete on " + installation + ", in this order: " + strings.Join(names, ", ")
	}
	if note != "" {
		out.Message += " " + note
	}
	return out, nil
}

// resyncBeforeWatch has a's record follow GitHub as the person before the
// watch decides — get_action's own read, with the GitHub token muster puts on
// the call as the bearer next to the forwarded identity — so an action whose
// pull requests were merged outside the manager is watched all the same. It
// answers the record as it is after, and the note for the answer when the
// pull requests could not be re-read: the record then stands as it was.
func (t *Tools) resyncBeforeWatch(ctx context.Context, a *actions.Action) (*actions.Action, string) {
	fresh, err := t.resyncCaller(ctx, a)
	if err != nil {
		return a, fmt.Sprintf("(The pull requests were not re-read from GitHub as you: %v; the watch read the record as it was.)", err)
	}
	return fresh, ""
}

// resultMessage is the action's result in one clause, or its state.
func resultMessage(a *actions.Action) string {
	if a.Status.Result == nil || a.Status.Result.Message == "" {
		return a.Status.State
	}
	return a.Status.Result.Message
}

// noteClause appends a note to a refusal.
func noteClause(note string) string {
	if note == "" {
		return ""
	}
	return " " + note
}

// watchedStage prioritizes merged rollouts over customer waits. Customer
// waits are re-read oldest first so each installation can reach enabled.
func watchedStage(a *actions.Action, r *actions.Rollout) (int, string) {
	last, waiting := -1, -1
	var why string
	for i, st := range r.Installations {
		switch st.State {
		case actions.StateEnabled, actions.StateDrifted:
			last = i
		case actions.StateWaitingForCustomer:
			if waiting < 0 || (st.WatchedAt == nil && r.Installations[waiting].WatchedAt != nil) ||
				(st.WatchedAt != nil && r.Installations[waiting].WatchedAt != nil && st.WatchedAt.Before(*r.Installations[waiting].WatchedAt)) {
				waiting = i
			}
		case actions.StateRollingOut:
			if allMerged(a, st.Name) {
				return i, ""
			}
			if why == "" {
				why = fmt.Sprintf("the pull requests of %s are not merged yet: the actor merges them with %s, and the watch follows", st.Name, ToolMergeAction)
			}
		case actions.StateFailed:
			if failedOnProbe(st) && allMerged(a, st.Name) {
				return i, ""
			}
			return -1, fmt.Sprintf("%s failed (%s); the action is over — only a stage that failed on a probe is re-read", st.Name, st.Message)
		default:
			return -1, fmt.Sprintf("%s is %s: nothing rolls out there yet", st.Name, orNotStarted(st.State))
		}
	}
	if waiting >= 0 {
		return waiting, ""
	}
	if why != "" {
		return -1, why
	}
	if last < 0 {
		return -1, "the action has no stage to watch"
	}
	return last, ""
}

func orNotStarted(state string) string {
	if state == "" {
		return "not started"
	}
	return state
}

// rolloutObjects is the rollout picture in res: the Flux objects the render's
// readiness probes read, whether every one is Ready, and whether one failed
// — a HelmRelease whose last release Flux reports failed will not become
// Ready on its own, so its stage is decided (failed on the red probe, re-read
// once the cause is fixed) instead of rolling out for good.
func rolloutObjects(res verify.Result) (objects []actions.RolloutObject, ready, failed bool) {
	objects = []actions.RolloutObject{}
	ready = true
	for _, f := range res.Features {
		for _, d := range f.Dimensions {
			if d.Live == nil {
				continue
			}
			for _, c := range d.Live.Checks {
				kind, _, _ := strings.Cut(c.Resource, ".")
				if c.Kind != string(render.HelmReleaseReady) && (c.Kind != string(render.Condition) || !verify.FluxObject(c.Resource)) {
					continue
				}
				if verify.NotCheckedByDesign(c) {
					continue
				}
				obj := actions.RolloutObject{Kind: kind, Namespace: c.Namespace, Name: c.Name, Revision: c.Revision, Message: c.Message}
				switch c.Mark {
				case verify.AsDefined:
					obj.Ready = conditionTrue
				case verify.Drifted:
					obj.Ready = conditionStatus(c.Message)
					if strings.HasPrefix(c.Message, verify.Unreconciled) {
						obj.Ready = conditionUnknown
					}
				}
				if obj.Ready != conditionTrue {
					ready = false
				}
				failed = failed || c.Failed
				objects = append(objects, obj)
			}
		}
	}
	return objects, ready, failed
}

// conditionStatus reads the status out of a condition check's message
// ("Ready=False: …" → False); "" when the message carries none.
func conditionStatus(message string) string {
	_, rest, ok := strings.Cut(message, "=")
	if !ok {
		return ""
	}
	status, _, _ := strings.Cut(rest, ":")
	return strings.TrimSpace(status)
}

// rolloutMessage is one line for a stage still rolling out: the objects not
// Ready, else what the proof of the merged revision waits for.
func rolloutMessage(objects []actions.RolloutObject, waits []rolloutWait) string {
	var notReady []string
	for _, o := range objects {
		if o.Ready != conditionTrue {
			notReady = append(notReady, fmt.Sprintf("%s %s/%s (%s)", o.Kind, o.Namespace, o.Name, orNotRead(o.Message)))
		}
	}
	if len(notReady) == 0 && len(waits) > 0 {
		return fmt.Sprintf("rolling out: %d of %d Ready, %s%s", len(objects), len(objects), waitingForMerge, strings.Join(waitLines(waits), "; "))
	}
	return fmt.Sprintf("rolling out: %d of %d Ready; not Ready: %s", len(objects)-len(notReady), len(objects), strings.Join(notReady, ", "))
}

// waitingForMerge opens what a stage whose objects are all Ready still waits
// for: the proof that the installation runs the merged revision.
const waitingForMerge = "not yet on the merged revision: "

// notRunning is the message of a stage that failed on the proof: a probe
// red, as for a release Flux gave up on, so the watch re-reads it — past the
// bound after its last merge (late), or read again after a failure.
func notRunning(waits []rolloutWait, late bool) string {
	when := "the installation is not proven to run the merged revision: "
	if late {
		when = fmt.Sprintf("the installation is not proven to run the merged revision %s after the last merge: ", rolloutBound)
	}
	return probeRed + when + strings.Join(waitLines(waits), "; ")
}

// orNotRead is an object's message in the stage's line: "not read" for none,
// and muster's auth_required by its cause alone — the watch's NotRead names
// the server and the sign-in once, not per object.
func orNotRead(message string) string {
	switch {
	case message == "":
		return "not read"
	case strings.HasPrefix(message, verify.NotConnected):
		return "not read: " + CauseAuthRequired
	}
	return message
}

// decideStage is what the live result says about a stage whose rollout is
// done: enabled when nothing is red; waiting for the customer when every red
// dimension is one the customer's own action holds up; otherwise failed for
// a stage that was rolling out or had failed already, drifted for one that
// had reached a state — unless only Flux objects Flux has not reconciled yet
// are red (reconciling): a parent release's upgrade rewrites its children's
// specs, by any change, and Flux catches up within minutes on its own, so an
// enabled stage or one waiting for the customer keeps its state and gets no
// new report.
func decideStage(prev string, res verify.Result) (state, message string, red []string) {
	red = redDimensions(res)
	switch res.State {
	case installations.StateDrifted:
		if prev == actions.StateRollingOut || prev == actions.StateFailed {
			return actions.StateFailed, probeRed + strings.Join(red, "; "), red
		}
		if (prev == actions.StateEnabled || prev == actions.StateWaitingForCustomer) && reconciling(res) {
			return prev, prev + " while Flux reconciles a change: " + strings.Join(red, "; "), red
		}
		return actions.StateDrifted, "drifted: " + strings.Join(red, "; "), red
	case installations.StateWaitingForCustomer:
		return actions.StateWaitingForCustomer, "the rollout is done and the customer's move is open: " + strings.Join(red, "; "), red
	}
	return actions.StateEnabled, "verified: " + summaryLine(res), nil
}

// reconciling says whether every red dimension of res is red only on Flux
// objects whose condition is from before their spec's last change
// (verify.Unreconciled), and one is.
func reconciling(res verify.Result) bool {
	found := false
	for _, f := range res.Features {
		for _, d := range f.Dimensions {
			if d.Mark != verify.Drifted {
				continue
			}
			if d.Live == nil {
				return false
			}
			for _, c := range d.Live.Checks {
				if c.Mark != verify.Drifted {
					continue
				}
				if !strings.HasPrefix(c.Message, verify.Unreconciled) {
					return false
				}
				found = true
			}
		}
	}
	return found
}

// verifyMoves says whether verify_installation's result moves a stage in
// state: a stage that has reached one. Rolling out is the watch's to carry,
// failed is over.
func verifyMoves(state string) bool {
	return state == actions.StateEnabled || state == actions.StateWaitingForCustomer || state == actions.StateDrifted
}

// settledState is the state a live read of a stage in state starts from —
// what a clean read answers: waiting for the customer and drifted are what a
// previous read saw, and a clean one says enabled.
func settledState(state string) installations.State {
	if verifyMoves(state) {
		return installations.StateEnabled
	}
	return installations.State(state)
}

// applyStage keeps the action rolling out until every stage is enabled or
// waiting for its customer. A probe failure stops unmerged stages; recovery
// queues those stages again without replacing a later stage's live result.
func applyStage(status *actions.Status, i int, prev string) {
	stages := status.Rollout.Installations
	st := stages[i]
	n := len(stages)
	recovering := prev == actions.StateFailed && st.State != actions.StateFailed
	if recovering {
		for j := i + 1; j < n; j++ {
			if stages[j].State == "" {
				stages[j].State, stages[j].Message = actions.StateRollingOut, stageQueued
			}
		}
	}
	if st.State == actions.StateFailed && prev != actions.StateFailed {
		current := &actions.Action{Spec: actions.Spec{Installations: names(stages)}, Status: *status}
		for j := i + 1; j < n; j++ {
			if !allMerged(current, stages[j].Name) {
				stages[j].State, stages[j].Message = "", "not started: the wave stopped at "+st.Name
			}
		}
	}
	for j, stage := range stages {
		if stage.State == actions.StateFailed {
			recordStageFailure(status, j)
			return
		}
	}
	if status.State == actions.StateFailed && !recovering {
		return
	}
	switch st.State {
	case actions.StateRollingOut:
		status.State = actions.StateRollingOut
		status.Result, status.Rollout.FinishedAt = nil, nil
	case actions.StateEnabled, actions.StateWaitingForCustomer:
		var waiting []string
		for _, s := range stages {
			switch s.State {
			case actions.StateWaitingForCustomer:
				waiting = append(waiting, s.Name)
			case actions.StateEnabled:
			default:
				status.State = actions.StateRollingOut
				status.Result, status.Rollout.FinishedAt = nil, nil
				return
			}
		}
		state := actions.StateEnabled
		message := fmt.Sprintf("%s is enabled: %s", st.Name, st.Message)
		if n > 1 {
			message = "every installation of the wave is verified: " + strings.Join(names(stages), ", ")
		}
		if len(waiting) > 0 {
			state = actions.StateWaitingForCustomer
			message = fmt.Sprintf("%s waits for the customer: %s", st.Name, st.Message)
			if n > 1 {
				message = "the rollout is done; waiting for the customer on: " + strings.Join(waiting, ", ")
			}
		}
		if status.Result == nil || status.Result.State != state || prev == actions.StateRollingOut || recovering ||
			(state == actions.StateWaitingForCustomer && status.Result.Message != message) {
			status.Result = &actions.Result{State: state, Message: message, At: now()}
		}
		status.State = state
		if status.Rollout.FinishedAt == nil {
			status.Rollout.FinishedAt = now()
		}
	case actions.StateDrifted:
		if n == 1 {
			status.State = actions.StateDrifted
		}
	}
}

func recordStageFailure(status *actions.Status, i int) {
	stages := status.Rollout.Installations
	stage := stages[i]
	message := fmt.Sprintf("%s failed: %s", stage.Name, stage.Message)
	if len(stages) > 1 {
		message = fmt.Sprintf("the wave stopped at %s (stage %d of %d): %s", stage.Name, i+1, len(stages), stage.Message)
	}
	if open := openPRs(status.PullRequests); len(open) > 0 {
		message += fmt.Sprintf("; %d pull request(s) stay open (%s)", len(open), prList(open))
	}
	status.State = actions.StateFailed
	if status.Result == nil || status.Result.State != actions.StateFailed || status.Result.Message != message || status.Result.At == nil {
		status.Result = &actions.Result{State: actions.StateFailed, Message: message, At: now()}
	}
	if status.Rollout.FinishedAt == nil {
		status.Rollout.FinishedAt = now()
	}
}

func names(stages []actions.InstallationRollout) []string {
	out := make([]string, 0, len(stages))
	for _, s := range stages {
		out = append(out, s.Name)
	}
	return out
}

// nextAfter says what follows the stage i's state.
func nextAfter(a *actions.Action, status actions.Status, i int) string {
	if status.State == actions.StateFailed {
		return "the action is failed on a probe: fix what it names and " + ToolWatchAction + " re-reads the stage — green, the wave goes on from it; or " + ToolDenyAction + " as the actor withdraws the action with the reason, closing the pull requests left open"
	}
	st := status.Rollout.Installations[i]
	switch st.State {
	case actions.StateEnabled, actions.StateWaitingForCustomer:
		if next := pendingStage(status); next >= 0 {
			stage := status.Rollout.Installations[next].Name
			current := *a
			current.Status = status
			if allMerged(&current, stage) {
				return ToolWatchAction + " reads the merged rollout of " + stage
			}
			return fmt.Sprintf("%s merges the pull requests of %s as the actor (%s); the watch follows", ToolMergeAction, stage, a.Spec.Actor.Login)
		}
		if status.State == actions.StateWaitingForCustomer {
			return "the customer's action; " + ToolWatchAction + " or " + ToolVerifyInstallation + " flips each waiting stage to enabled once it is done"
		}
		return "nothing: the action is " + status.State
	case actions.StateDrifted:
		return "the installation is off its definition: reconcile it, or " + ToolVerifyInstallation + " once it is back"
	}
	return ""
}

func pendingStage(status actions.Status) int {
	for i, stage := range status.Rollout.Installations {
		switch stage.State {
		case actions.StateRollingOut, actions.StatePendingApproval, actions.StateReadyToMerge:
			return i
		}
	}
	return -1
}

// redDimensions names the drifted dimensions of res — live ones and
// anonymous probes — each with what was seen.
func redDimensions(res verify.Result) []string {
	var red []string
	for _, f := range res.Features {
		for _, d := range f.Dimensions {
			if d.Mark != verify.Drifted {
				continue
			}
			red = append(red, fmt.Sprintf("%s (%s): %s", d.ID, f.ID, detailOf(d)))
		}
	}
	return red
}

// newerDefinition opens what the watch says of a planned change on the live
// half: the definition renders a leaf the action's commit never wrote and
// the installation never had, which the migration list names.
const newerDefinition = "newer definition, not this action's: "

// plannedDimensions names the dimensions of res whose only differences are
// planned changes — a leaf a definition released after the action's commit
// renders, named by the migration list — each with the reasons.
func plannedDimensions(res verify.Result) []string {
	var out []string
	for _, f := range res.Features {
		for _, d := range f.Dimensions {
			if d.Mark == verify.Planned {
				out = append(out, fmt.Sprintf("%s (%s): %s%s", d.ID, f.ID, newerDefinition, plannedReasons(d)))
			}
		}
	}
	return out
}

// plannedReasons are the reasons of a dimension's planned changes, each
// once, in the order of its differences.
func plannedReasons(d verify.Dimension) string {
	var reasons []string
	for _, diff := range d.Differences {
		if diff.Planned != "" && !slices.Contains(reasons, diff.Planned) {
			reasons = append(reasons, diff.Planned)
		}
	}
	return strings.Join(reasons, "; ")
}

// detailOf is one line of what a dimension saw: its reason, its planned
// changes with their reasons, its first difference, its first red check
// with the definition's note, or a probe's failed request.
func detailOf(d verify.Dimension) string {
	switch {
	case d.Reason != "":
		return d.Reason
	case d.Mark == verify.Planned && len(d.Differences) > 0:
		return fmt.Sprintf("%d planned change(s): %s", len(d.Differences), plannedReasons(d))
	case len(d.Differences) > 0:
		return fmt.Sprintf("%d difference(s), the first at %s %s", len(d.Differences), d.Differences[0].Object, d.Differences[0].Path)
	case d.Live != nil:
		for _, c := range d.Live.Checks {
			if c.Mark == verify.AsDefined {
				continue
			}
			msg := c.Message
			if c.Note != "" {
				msg += " — " + c.Note
			}
			return msg
		}
		if len(d.Live.Checks) > 0 {
			return d.Live.Checks[0].Message
		}
	case d.Probe != nil:
		for _, r := range d.Probe.Requests {
			if !r.OK {
				return r.URL + " answered " + r.Answer()
			}
		}
	}
	return string(d.Mark)
}

// summaryLine is a result's marks in one clause, drifted first, then the
// dimensions not checked by design.
func summaryLine(res verify.Result) string {
	var parts []string
	for _, m := range []verify.Mark{verify.Drifted, verify.DiffersByInput, verify.Planned, verify.AsDefined, verify.NotChecked} {
		if n := res.Summary[m]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, m))
		}
	}
	if c := verify.ByDesignClause(res.ByDesign); c != "" {
		parts = append(parts, c)
	}
	return strings.Join(parts, ", ")
}

// probesOf records the checked dimensions of res — the live ones and the
// anonymous probes — as the action's probe entries for installation.
func probesOf(installation string, res verify.Result) []actions.Probe {
	var out []actions.Probe
	for _, f := range res.Features {
		for _, d := range f.Dimensions {
			if d.Kind != definitions.KindLive && d.Kind != definitions.KindProbe {
				continue
			}
			if d.Kind == definitions.KindProbe && d.Mark == verify.NotChecked && d.Reason == verify.ReasonRepositorySide {
				continue
			}
			p := actions.Probe{ID: d.ID, Installation: installation, Result: string(d.Mark), At: now()}
			if d.Mark != verify.AsDefined || d.Reason != "" {
				p.Message = detailOf(d)
			}
			out = append(out, p)
		}
	}
	return out
}

// mergeProbes replaces installation's entries of the ids fresh carries with
// fresh, keeping every other entry.
func mergeProbes(existing []actions.Probe, installation string, fresh []actions.Probe) []actions.Probe {
	seen := map[string]bool{}
	for _, p := range fresh {
		seen[p.ID] = true
	}
	kept := existing[:0:0]
	for _, p := range existing {
		if p.Installation != installation || !seen[p.ID] {
			kept = append(kept, p)
		}
	}
	return append(kept, fresh...)
}

// customerActions renders the customer actions of the inputs on record and
// sorts them by what the live half read (sortActions).
func customerActions(def installations.Capability, inputs map[string]any, res verify.Result) (open, done []render.Action) {
	in, err := def.Parse(inputs)
	if err != nil {
		return nil, nil
	}
	rendered, err := def.Render(inputs, in.SuppliedMarkers(), render.ModeCompare)
	if err != nil {
		return nil, nil
	}
	return sortActions(rendered.Actions, res)
}

// sortActions sorts the customer's actions by what the live half read: an
// action is done once the live dimension it holds up read as defined — the
// model key's Secret in place and the ModelConfig's key resolved — and open while
// that dimension is red or could not be read; an action that holds up no
// dimension stays open, nothing reads it done. The definition lists the
// actions; the installation says which are done.
func sortActions(rendered []render.Action, res verify.Result) (open, done []render.Action) {
	for _, a := range rendered {
		if a.State != render.WaitingForCustomer {
			continue
		}
		if res.Settled(a.Dimension) {
			done = append(done, a)
			continue
		}
		open = append(open, a)
	}
	return open, done
}

// reportLimit is what the gateway takes in one result (mrkdwn ≤ 3000).
const reportLimit = 2900

// report is the stage's report for the review's thread: the state, the pull
// requests, the rollout per object, each probe by mark, the customer actions
// still open and the ones the installation reads done, and what follows;
// waits, when the stage failed on the proof of the merged revision, are what
// it does not run yet; recovered, when the stage had failed on a probe, is
// the stop it read itself out of; private and notRead say up front that the manager does not
// reach the installation's endpoints and name the reads not made, each with
// what makes it work. Never a value.
func (t *Tools) report(a *actions.Action, status actions.Status, i int, res verify.Result, waits []rolloutWait, open, done []render.Action, recovered, private string, notRead []NotRead) string {
	stages := status.Rollout.Installations
	st := stages[i]
	var b strings.Builder
	fmt.Fprintf(&b, "*%s* is *%s*", st.Name, st.State)
	if len(stages) > 1 {
		fmt.Fprintf(&b, " (stage %d of %d)", i+1, len(stages))
	}
	fmt.Fprintf(&b, " — watched as %s.", st.WatchedBy)
	if private != "" {
		b.WriteString("\n" + private)
	}
	if recovered != "" {
		fmt.Fprintf(&b, "\nRecovered: the stage had failed (%s); the re-read finds it as it should be, and the wave goes on from here.", recovered)
	}
	var prs []actions.PullRequest
	for _, k := range a.StagePullRequests(st.Name) {
		prs = append(prs, a.Status.PullRequests[k])
	}
	if len(prs) > 0 {
		fmt.Fprintf(&b, "\nPull requests: %s.", prLinks(prs))
	}
	if len(st.Objects) > 0 {
		b.WriteString("\nRollout: ")
		var lines []string
		for _, o := range st.Objects {
			line := fmt.Sprintf("%s %s/%s Ready=%s", o.Kind, o.Namespace, o.Name, orUnknown(o.Ready))
			if o.Revision != "" {
				line += " (" + o.Revision + ")"
			}
			if o.Ready != conditionTrue && o.Message != "" {
				line += ": " + o.Message
			}
			lines = append(lines, line)
		}
		b.WriteString(strings.Join(lines, " · "))
	}
	green, notChecked := 0, []string{}
	var red, planned []string
	for _, f := range res.Features {
		for _, d := range f.Dimensions {
			if d.Kind != definitions.KindLive && d.Kind != definitions.KindProbe {
				continue
			}
			switch d.Mark {
			case verify.AsDefined:
				green++
			case verify.NotChecked:
				// One by design is the private note's, no gap.
				if d.Reason != verify.ReasonRepositorySide && !d.ByDesign {
					notChecked = append(notChecked, d.ID)
				}
			case verify.Planned:
				planned = append(planned, fmt.Sprintf("🔵 %s (%s): %s%s", d.ID, f.ID, newerDefinition, plannedReasons(d)))
			default:
				red = append(red, fmt.Sprintf("❌ %s (%s): %s", d.ID, f.ID, detailOf(d)))
			}
		}
	}
	fmt.Fprintf(&b, "\nProbes: ✅ %d as defined", green)
	if st.State == actions.StateFailed {
		for _, w := range waits {
			b.WriteString("\n❌ " + waitingForMerge + w.what)
		}
	}
	for _, r := range red {
		b.WriteString("\n" + r)
	}
	for _, p := range planned {
		b.WriteString("\n" + p)
	}
	if len(notChecked) > 0 {
		sort.Strings(notChecked)
		fmt.Fprintf(&b, "\n⚪ %d not checked: %s", len(notChecked), strings.Join(notChecked, ", "))
	}
	for _, n := range notRead {
		b.WriteString("\n⚪ not read — " + n.Line())
	}
	if len(open) > 0 {
		b.WriteString("\nOpen customer actions:")
		for _, ca := range open {
			fmt.Fprintf(&b, "\n• %s (%s)", ca.Note, ca.ID)
		}
	}
	if len(done) > 0 {
		ids := make([]string, 0, len(done))
		for _, ca := range done {
			ids = append(ids, ca.ID)
		}
		fmt.Fprintf(&b, "\nCustomer actions done: %s.", strings.Join(ids, ", "))
	}
	switch {
	case status.State == actions.StateFailed:
		if openPRs := openPRs(status.PullRequests); len(openPRs) > 0 {
			fmt.Fprintf(&b, "\nThe action is failed; %d pull request(s) stay open: %s.", len(openPRs), prLinks(openPRs))
		} else {
			b.WriteString("\nThe action is failed.")
		}
	case st.State == actions.StateEnabled || st.State == actions.StateWaitingForCustomer:
		if next := pendingStage(status); next >= 0 {
			current := *a
			current.Status = status
			if allMerged(&current, stages[next].Name) {
				fmt.Fprintf(&b, "\nNext: %s reads the merged rollout of *%s*.", ToolWatchAction, stages[next].Name)
			} else {
				fmt.Fprintf(&b, "\nNext: %s merges the pull requests of *%s*.", a.Spec.Actor.Login, stages[next].Name)
			}
		} else {
			fmt.Fprintf(&b, "\nDone: the action is %s.", status.State)
		}
	}
	text := b.String()
	if len(text) > reportLimit {
		text = text[:reportLimit] + "…"
	}
	return text
}

func orUnknown(ready string) string {
	if ready == "" {
		return "?"
	}
	return ready
}

// stageIndex is the index of installation's stage in r, or -1.
func stageIndex(r *actions.Rollout, installation string) int {
	for i, st := range r.Installations {
		if st.Name == installation {
			return i
		}
	}
	return -1
}
