package tools

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/giantswarm/gitops-commit/forge"
	"github.com/giantswarm/gitops-commit/provenance"
	tooldescmcpgo "github.com/giantswarm/mcp-toolkit/tooldesc/mcpgo"
	urlelicitationmcpgo "github.com/giantswarm/mcp-toolkit/urlelicitation/mcpgo"
	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/giantswarm/giantswarm-platform-manager/internal/actions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/approvals"
	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/internal/identity"
	"github.com/giantswarm/giantswarm-platform-manager/internal/plan"
)

// The approval tools: the two buttons of the Team review, called by the
// gateway through muster as the clicking member, and the actor's merge.
const (
	ToolApproveAction = "approve_action"
	ToolDenyAction    = "deny_action"
	ToolMergeAction   = "merge_action"
)

// The approval tools' arguments.
const (
	ArgAction = "action"
	ArgReason = "reason"
)

// Decision is what approve_action and deny_action answer: the message the
// gateway shows the team, and the Action as recorded.
type Decision struct {
	Message string          `json:"message"`
	Action  *actions.Action `json:"action,omitempty"`
}

// MergeResult is merge_action's answer.
type MergeResult struct {
	Message string          `json:"message"`
	Action  *actions.Action `json:"action,omitempty"`
	// Merged are the pull requests merged by this call, in order.
	Merged []actions.PullRequest `json:"merged"`
	// Waiting names the pull request the merge stopped at and why, when it did.
	Waiting string `json:"waiting,omitempty"`
	// Stage is the installation whose pull requests this call merged.
	Stage string `json:"stage,omitempty"`
}

func (t *Tools) registerApprovalTools(s *mcpserver.MCPServer) {
	s.AddTool(mcp.NewTool(ToolApproveAction,
		tooldescmcpgo.Describe("Approve an action's pull requests as a member of the owning team: the Team review's Approve button. Not your own.",
			"Submits an approving review on every pull request of the action as you and records the decision on the Action. The actor then merges with "+ToolMergeAction+"."),
		mcp.WithIdempotentHintAnnotation(true), mcp.WithDestructiveHintAnnotation(false),
		mcp.WithString(ArgAction, mcp.Required(), mcp.Description("The Action's name (the action id of the review).")),
	), t.approveAction)
	s.AddTool(mcp.NewTool(ToolDenyAction,
		tooldescmcpgo.Describe("Deny a pending action, or withdraw your own merged one: closes its open pull requests and records the reason.",
			"The Deny button of the Team review; any member may deny, the actor included, and a failed action whose approval is undecided is denied the same way. A merged action is withdrawn by its actor alone, once it failed or was reverted, or a revert is found now on the default branch; with nothing taken back it is refused. The review's thread is told."),
		mcp.WithIdempotentHintAnnotation(true), mcp.WithDestructiveHintAnnotation(true),
		mcp.WithString(ArgAction, mcp.Required(), mcp.Description("The Action's name.")),
		mcp.WithString(ArgReason, mcp.Required(), mcp.Description("Why the action is denied or withdrawn; recorded on the Action and, for a withdrawal, in the review's thread.")),
	), t.denyAction)
	s.AddTool(mcp.NewTool(ToolMergeAction,
		tooldescmcpgo.Describe("Merge an approved action's pull requests as its actor, in dependency order, each once its checks are green.",
			"The Action moves to rolling out and the review's thread is told; follow it with "+ToolWatchAction+". Before the approval it answers what the action waits for and posts the review if none is up. Pending checks stop the call: call again."),
		mcp.WithIdempotentHintAnnotation(true), mcp.WithDestructiveHintAnnotation(true),
		mcp.WithString(ArgAction, mcp.Required(), mcp.Description("The Action's name.")),
	), t.relayURLElicitations(t.mergeAction))
}

// musterTool is the call name of one of the manager's tools through muster:
// what the gateway's buttons call, and what the watch loops back to.
func musterTool(name string) string { return "x_" + ToolPrefix + "_" + name }

// pendingAction loads the action args name and refuses one that is not
// pending approval or ready to merge — the approval refuses the latter
// itself, naming its merge — a call without a caller, and a manager without
// the records.
func (t *Tools) pendingAction(ctx context.Context, tool string, args map[string]any) (*actions.Action, *identity.Identity, error) {
	return t.loadAction(ctx, tool, args, actions.StatePendingApproval, actions.StateReadyToMerge)
}

// loadAction loads the action args name — the record following GitHub first,
// as the caller: a pull request merged or closed outside the manager decides
// before the tools do — and refuses one whose state is not among states, a
// call without a caller, and a manager without the records.
func (t *Tools) loadAction(ctx context.Context, tool string, args map[string]any, states ...string) (*actions.Action, *identity.Identity, error) {
	id, ok := identity.FromContext(ctx)
	if !ok {
		return nil, nil, fmt.Errorf("%s needs a caller: the request carried no identity to decide as", tool)
	}
	if t.d.Actions == nil || t.d.Remote == nil {
		return nil, nil, fmt.Errorf("%s: the manager runs without the Action records or a git remote (chart actions.enabled); nothing to decide on", tool)
	}
	name, _ := args[ArgAction].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, nil, fmt.Errorf("%s needs %s", tool, ArgAction)
	}
	a, err := t.d.Actions.Get(ctx, name)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", tool, err)
	}
	a = t.resyncAs(ctx, a)
	if (tool == ToolApproveAction || tool == ToolMergeAction) && (a.Status.State == actions.StatePendingApproval || a.Status.State == actions.StateReadyToMerge) && a.Status.Commit != nil && !a.Status.Commit.Complete {
		return nil, nil, fmt.Errorf("%s: action %s is still creating pull requests; deny it to stop creation", tool, a.Name)
	}
	if !slices.Contains(states, a.Status.State) {
		return nil, nil, fmt.Errorf("%s: action %s is %s, not %s%s", tool, a.Name, a.Status.State, strings.Join(states, " or "), decidedBy(a))
	}
	return a, id, nil
}

func decidedBy(a *actions.Action) string {
	if a.Status.Approval == nil || a.Status.Approval.Decision == "" {
		return ""
	}
	return fmt.Sprintf(" (%s by %s)", a.Status.Approval.Decision, a.Status.Approval.DecidedBy)
}

func (t *Tools) approveAction(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return result(t.approve(ctx, req.GetArguments()))
}

func (t *Tools) approve(ctx context.Context, args map[string]any) (any, error) {
	a, id, err := t.pendingAction(ctx, ToolApproveAction, args)
	if err != nil {
		return nil, err
	}
	if noReview(a) {
		return nil, fmt.Errorf("%s: action %s targets test installations alone and needs no review: %s merges it with %s", ToolApproveAction, a.Name, a.Spec.Actor.Login, ToolMergeAction)
	}
	// The actor by login, and by GitHub's id where both are known: a login
	// can be renamed, the id stays.
	if id.Login == a.Spec.Actor.Login || (id.ID != 0 && id.ID == a.Spec.Actor.ID) {
		t.d.Log.Info("action_approval_actor_refused", identity.LogAttr(ctx), "action", a.Name)
		t.auditGovernance(ctx, "governance_change_self_approval_refused", a)
		return nil, fmt.Errorf("%s: action %s is yours (%s): a second person of the team decides; Deny withdraws it", ToolApproveAction, a.Name, id.Login)
	}
	membership := ""
	if len(actions.GovernanceOf(a)) > 0 {
		m, err := t.governanceReviewer(ctx, id)
		if err != nil {
			t.auditGovernance(ctx, "governance_change_approval_refused", a, "approver", id.Login, "reason", err.Error())
			return nil, err
		}
		membership = m
	}
	if a.Status.Approval != nil && a.Status.Approval.Decision != "" {
		return nil, fmt.Errorf("%s: action %s is already %s by %s", ToolApproveAction, a.Name, a.Status.Approval.Decision, a.Status.Approval.DecidedBy)
	}
	token, _ := identity.TokenFromContext(ctx)
	remote, err := t.d.Remote(token)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ToolApproveAction, err)
	}
	body := fmt.Sprintf("Approved through the Team review of action %s, as %s.", a.Name, id.Login)
	for _, pr := range a.Status.PullRequests {
		if pr.State != actions.PullRequestOpen {
			continue
		}
		cpr, err := commitPR(pr)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ToolApproveAction, err)
		}
		if err := remote.Approve(ctx, cpr, body); err != nil {
			return nil, fmt.Errorf("%s: approving review on %s#%d as %s: %w", ToolApproveAction, pr.Repository, pr.Number, id.Login, remoteError(pr.Repository, err))
		}
	}
	status := a.Status
	approval := *approvalOf(&status)
	approval.Decision, approval.DecidedBy, approval.At = actions.DecisionApproved, id.Login, now()
	status.Approval = &approval
	a, err = t.d.Actions.UpdateStatus(ctx, a, status)
	if err != nil {
		return nil, fmt.Errorf("%s: the approving reviews are submitted and the action could not record the decision: %w", ToolApproveAction, err)
	}
	t.d.Log.Info("action_approved", identity.LogAttr(ctx), "action", a.Name, "pullRequests", len(a.Status.PullRequests))
	t.auditGovernance(ctx, "governance_change_approved", a, "approver", id.Login, "approverId", id.ID, "membership", membership)
	return Decision{Action: a, Message: fmt.Sprintf("%s approved action %s: approving reviews submitted on %d pull request(s) (%s); %s merges them as the actor with %s once the checks are green.",
		id.Login, a.Name, len(a.Status.PullRequests), prList(a.Status.PullRequests), a.Spec.Actor.Login, ToolMergeAction)}, nil
}

func (t *Tools) denyAction(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return result(t.deny(ctx, req.GetArguments()))
}

// deny withdraws an action pending approval: its pull requests are closed as
// the member and it moves to denied. A failed action whose approval is not
// decided is denied too — a commit that failed after opening pull requests
// closes them itself, and the denial closes whatever it could not (the
// remote refused a close) and records the reason; the action stays failed,
// the failure being its result. A merged action — failed after its approval,
// reverted, or still reading its change live — is its actor's to withdraw
// (withdraw).
func (t *Tools) deny(ctx context.Context, args map[string]any) (any, error) {
	a, id, err := t.loadAction(ctx, ToolDenyAction, args, actions.StatePendingApproval, actions.StateReadyToMerge, actions.StateFailed, actions.StateDenied, actions.StateReverted, actions.StateRollingOut, actions.StateWaitingForCustomer, actions.StateEnabled, actions.StateDrifted)
	if err != nil {
		return nil, err
	}
	reason, _ := args[ArgReason].(string)
	reason = strings.TrimSpace(reason)
	if withdrawal(a) {
		return t.withdraw(ctx, a, id, reason)
	}
	// An action that needs no review is denied like one pending the team's
	// decision until it is merged.
	if a.Status.Approval != nil && a.Status.Approval.Decision != "" && !noReview(a) && !denialPending(a) {
		return nil, fmt.Errorf("%s: action %s is already %s by %s", ToolDenyAction, a.Name, a.Status.Approval.Decision, a.Status.Approval.DecidedBy)
	}
	if reason == "" {
		return nil, fmt.Errorf("%s needs %s: the denial is recorded with it", ToolDenyAction, ArgReason)
	}
	token, _ := identity.TokenFromContext(ctx)
	remote, err := t.d.Remote(token)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ToolDenyAction, err)
	}
	if err := t.recordCommitStatus(ctx, a, func(status *actions.Status) error {
		if !slices.Contains([]string{actions.StatePendingApproval, actions.StateReadyToMerge, actions.StateFailed, actions.StateDenied}, status.State) {
			return fmt.Errorf("%s: action %s is %s; read it again before deciding", ToolDenyAction, a.Name, status.State)
		}
		if status.Approval != nil && status.Approval.Decision != "" && status.Approval.Decision != actions.DecisionNotRequired && !denialPending(&actions.Action{Status: *status}) {
			return fmt.Errorf("%s: action %s is already %s by %s", ToolDenyAction, a.Name, status.Approval.Decision, status.Approval.DecidedBy)
		}
		approval := *approvalOf(status)
		approval.Decision, approval.DecidedBy, approval.Reason, approval.At = actions.DecisionDenied, id.Login, reason, now()
		status.Approval = &approval
		if status.State == actions.StateFailed {
			if status.Result == nil {
				status.Result = &actions.Result{State: actions.StateFailed, At: now()}
			}
			status.Result.Message += fmt.Sprintf("; denied by %s: %s", id.Login, reason)
		} else {
			status.State = actions.StateDenied
			status.Result = &actions.Result{State: actions.StateDenied, Message: fmt.Sprintf("denied by %s: %s", id.Login, reason), At: now()}
			if status.Rollout != nil {
				for i := range status.Rollout.Installations {
					if state := status.Rollout.Installations[i].State; state == actions.StatePendingApproval || state == actions.StateReadyToMerge {
						status.Rollout.Installations[i].State = actions.StateDenied
					}
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	prs := slices.Clone(a.Status.PullRequests)
	open := len(openPRs(prs))
	left := closeOpen(ctx, remote, prs)
	if err := t.recordCommitStatus(ctx, a, func(status *actions.Status) error {
		for _, pr := range prs {
			if pr.State != actions.PullRequestClosed {
				continue
			}
			for index := range status.PullRequests {
				if status.PullRequests[index].Repository == pr.Repository && status.PullRequests[index].Number == pr.Number {
					status.PullRequests[index].State = actions.PullRequestClosed
				}
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("%s: the action could not record cleanup: %w", ToolDenyAction, err)
	}
	if len(left) > 0 {
		return nil, fmt.Errorf("%s: closing as %s: %s", ToolDenyAction, id.Login, strings.Join(left, "; "))
	}
	t.d.Log.Info("action_denied", identity.LogAttr(ctx), "action", a.Name, "state", a.Status.State, "pullRequests", len(a.Status.PullRequests), "closed", open)
	return Decision{Action: a, Message: fmt.Sprintf("%s denied action %s (%s): %s — %d pull request(s) closed (%s).", id.Login, a.Name, a.Status.State, reason, open, prList(a.Status.PullRequests))}, nil
}

func denialPending(a *actions.Action) bool {
	return a.Status.Approval != nil && a.Status.Approval.Decision == actions.DecisionDenied && (len(openPRs(a.Status.PullRequests)) > 0 || (a.Status.Commit != nil && len(a.Status.Commit.Pending) > 0))
}

func (t *Tools) mergeAction(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return result(t.merge(ctx, req.GetArguments()))
}

func (t *Tools) merge(ctx context.Context, args map[string]any) (any, error) {
	a, id, err := t.loadAction(ctx, ToolMergeAction, args, actions.StatePendingApproval, actions.StateReadyToMerge, actions.StateRollingOut, actions.StateWaitingForCustomer)
	if err != nil {
		return nil, err
	}
	if id.Login != a.Spec.Actor.Login {
		return nil, fmt.Errorf("%s: the pull requests of action %s are merged as its actor (%s), and you are %s", ToolMergeAction, a.Name, a.Spec.Actor.Login, id.Login)
	}
	if !decided(a) {
		return t.awaitApproval(ctx, a)
	}
	token, _ := identity.TokenFromContext(ctx)
	remote, err := t.d.Remote(token)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ToolMergeAction, err)
	}
	status := a.Status
	status.Rollout = stagesOf(a)
	res := MergeResult{Merged: []actions.PullRequest{}}
	stages := status.Rollout.Installations
	for i := range stages {
		st := &stages[i]
		if st.State == actions.StateEnabled || (st.State == actions.StateWaitingForCustomer && i+1 < len(stages)) {
			continue
		}
		// A merged stage needs its rollout verified before another merge.
		if allMerged(a, st.Name) {
			return nil, stageNotEnabled(a, *st)
		}
		// An approved governance change merges only onto the record its plan
		// compared with.
		if err := t.governanceRecordCurrent(ctx, a, st.Name); err != nil {
			return nil, err
		}
		// The releases running now, read before the stage's merges: Flux's
		// history may have dropped them by the first watch.
		running := t.runningReleases(ctx, a, st.Name)
		if err := urlelicitationmcpgo.PendingInput(ctx); err != nil {
			return nil, err
		}
		// This stage's pull requests are merged now, in order, each once green.
		for _, k := range a.StagePullRequests(st.Name) {
			pr := status.PullRequests[k]
			if pr.State == actions.PullRequestMerged {
				continue
			}
			cpr, err := commitPR(pr)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", ToolMergeAction, err)
			}
			err = forge.Merge(ctx, remote, cpr, true)
			switch {
			case err == nil:
				// The merge commit is not answered here; the next read of
				// the record fills it in from GitHub — and reads the
				// repository's tree again, whoever validated it last.
				t.d.Files.Invalidate(pr.Repository)
				status.PullRequests[k].State, status.PullRequests[k].MergedBy, status.PullRequests[k].MergedAt = actions.PullRequestMerged, id.Login, now()
				recordRunning(st, pr, running)
				res.Merged = append(res.Merged, status.PullRequests[k])
				continue
			case errors.Is(err, forge.ErrChecksPending):
				res.Waiting = fmt.Sprintf("%s#%d: checks pending", pr.Repository, pr.Number)
			case errors.Is(err, forge.ErrChecksFailed):
				res.Waiting = fmt.Sprintf("%s#%d: a check failed", pr.Repository, pr.Number)
			case errors.Is(err, forge.ErrHeadMoved):
				return nil, t.fail(ctx, ToolMergeAction, a, nil, status.PullRequests, fmt.Errorf("%s#%d: %w — the approval covered the head the pull request was opened with; open a new action", pr.Repository, pr.Number, err))
			default:
				if _, err2 := t.d.Actions.UpdateStatus(ctx, a, status); err2 != nil {
					return nil, fmt.Errorf("%s: %w; and the action could not record the pull requests merged so far: %v", ToolMergeAction, remoteError(pr.Repository, err), err2)
				}
				return nil, fmt.Errorf("%s: merging %s#%d as %s: %w", ToolMergeAction, pr.Repository, pr.Number, id.Login, remoteError(pr.Repository, err))
			}
			break
		}
		if res.Waiting == "" {
			startStage(&status, i)
			res.Stage = st.Name
		}
		break
	}
	if res.Waiting == "" && res.Stage == "" {
		return nil, fmt.Errorf("%s: every stage of action %s is enabled; nothing is left to merge", ToolMergeAction, a.Name)
	}
	a, err = t.d.Actions.UpdateStatus(ctx, a, status)
	if err != nil {
		return nil, fmt.Errorf("%s: %d pull request(s) merged (%s) and the action could not record it: %w", ToolMergeAction, len(res.Merged), prList(res.Merged), err)
	}
	res.Action = a
	t.d.Log.Info("action_merge", identity.LogAttr(ctx), "action", a.Name, "state", a.Status.State, "merged", len(res.Merged), "waiting", res.Waiting, "stage", res.Stage)
	if len(res.Merged) > 0 {
		t.auditGovernanceStage(ctx, "governance_change_merged", a, mergedStage(a, res.Merged), res.Merged)
	}
	if res.Waiting != "" {
		res.Message = fmt.Sprintf("%d pull request(s) merged as %s (%s); the merge stopped at %s — call %s again once it is green.", len(res.Merged), id.Login, prList(res.Merged), res.Waiting, ToolMergeAction)
		return res, nil
	}
	res.Message = fmt.Sprintf("the pull requests of %s are merged as %s (%s); %s is rolling out — %s reads its rollout and runs the probes as you, and carries it to enabled%s.", res.Stage, id.Login, prList(res.Merged), res.Stage, ToolWatchAction, nextStage(a, res.Stage))
	// The stage of an approved governance change is merged through the
	// manager: what the team reviewed is the installation's record now.
	if note := t.recordReviewed(ctx, a, res.Stage); note != "" {
		res.Message += " " + note
	}
	if noReview(a) {
		if note := t.tellStandup(ctx, a, stageMerge{by: id.Login, stage: res.Stage, pullRequests: res.Merged}); note != "" {
			res.Message += " " + note
		}
		return res, nil
	}
	if note := t.postResult(ctx, a, fmt.Sprintf("Merged as %s: %s. *%s* is rolling out — the rollout and the probes follow here.", id.Login, prLinks(res.Merged), res.Stage)); note != "" {
		res.Message += " " + note
	}
	return res, nil
}

// mergedStage is the installation whose stage the merged pull requests
// belong to.
func mergedStage(a *actions.Action, merged []actions.PullRequest) string {
	for _, n := range a.Spec.Installations {
		for _, k := range a.StagePullRequests(n) {
			pr := a.Status.PullRequests[k]
			for _, m := range merged {
				if m.Repository == pr.Repository && m.Number == pr.Number {
					return n
				}
			}
		}
	}
	return ""
}

// decided says whether the action's merge may go ahead: the team approved
// it, it needs no review (test installations alone), or every pull request
// of its stage in flight was merged outside the manager already — the
// repositories' own merge path let it through, and the manager does not
// second-guess it for the stages that follow.
//
// A governance change is decided by the team's approval alone: a stage
// merged outside the manager does not carry the stages after it.
func decided(a *actions.Action) bool {
	if a.Status.Approval == nil {
		return false
	}
	switch a.Status.Approval.Decision {
	case actions.DecisionApproved, actions.DecisionNotRequired:
		return true
	case actions.DecisionMergedWithoutApproval:
		return len(actions.GovernanceOf(a)) == 0
	}
	return false
}

// noReview says whether the action needs no Team review: every target is
// one of Giant Swarm's test installations.
func noReview(a *actions.Action) bool {
	return a.Status.Approval != nil && a.Status.Approval.Decision == actions.DecisionNotRequired
}

// startStage starts the rollout clock and queues stages without a live result.
func startStage(status *actions.Status, i int) {
	stages := status.Rollout.Installations
	stages[i].State, stages[i].Message = actions.StateRollingOut, "the pull requests are merged; Flux reconciles the installation — "+ToolWatchAction+" reads its rollout and runs the probes"
	for j := i + 1; j < len(stages); j++ {
		switch stages[j].State {
		case "", actions.StatePendingApproval, actions.StateReadyToMerge:
			stages[j].State, stages[j].Message = actions.StateRollingOut, stageQueued
		}
	}
	applyStage(status, i, actions.StateRollingOut)
	if status.Rollout.StartedAt == nil {
		status.Rollout.StartedAt = now()
	}
}

func stageNotEnabled(a *actions.Action, st actions.InstallationRollout) error {
	next := ""
	if i := stageIndex(a.Status.Rollout, st.Name); i >= 0 && i+1 < len(a.Spec.Installations) {
		next = fmt.Sprintf("; the pull requests of %s are merged once it is", a.Spec.Installations[i+1])
	}
	switch st.State {
	case actions.StateWaitingForCustomer:
		return fmt.Errorf("%s: %s waits for the customer (%s) — %s flips it to enabled once the customer's action is done%s", ToolMergeAction, st.Name, st.Message, ToolWatchAction, next)
	default:
		return fmt.Errorf("%s: %s is %s — its pull requests are merged, and %s reads its rollout and runs the probes as you, carrying it to enabled%s", ToolMergeAction, st.Name, st.State, ToolWatchAction, next)
	}
}

// stagesOf is the action's rollout with one entry per installation of the
// wave, in order — the entries as recorded, the missing ones in the action's
// state (pending approval or ready to merge before the first merge).
func stagesOf(a *actions.Action) *actions.Rollout {
	r := &actions.Rollout{}
	if a.Status.Rollout != nil {
		r.StartedAt, r.FinishedAt = a.Status.Rollout.StartedAt, a.Status.Rollout.FinishedAt
	}
	for _, name := range a.Spec.Installations {
		r.Installations = append(r.Installations, actions.InstallationRollout{Name: name, State: a.Status.State})
	}
	if a.Status.Rollout != nil {
		for _, rec := range a.Status.Rollout.Installations {
			for i := range r.Installations {
				if r.Installations[i].Name == rec.Name {
					r.Installations[i] = rec
				}
			}
		}
	}
	return r
}

// allMerged says whether every pull request of the stage is merged.
func allMerged(a *actions.Action, installation string) bool {
	for _, k := range a.StagePullRequests(installation) {
		if a.Status.PullRequests[k].State != actions.PullRequestMerged {
			return false
		}
	}
	return true
}

func openPRs(prs []actions.PullRequest) []actions.PullRequest {
	var open []actions.PullRequest
	for _, pr := range prs {
		if pr.State == actions.PullRequestOpen {
			open = append(open, pr)
		}
	}
	return open
}

// nextStage names the stage after installation, or "".
func nextStage(a *actions.Action, installation string) string {
	for i, n := range a.Spec.Installations {
		if n == installation && i+1 < len(a.Spec.Installations) {
			return "; once its rollout is verified, the pull requests of " + a.Spec.Installations[i+1] + " are merged next"
		}
	}
	return ""
}

// awaitApproval is merge_action before the decision: the review is posted
// when none is up, re-posted when the gateway no longer holds it, and the
// answer says what the action waits for.
func (t *Tools) awaitApproval(ctx context.Context, a *actions.Action) (any, error) {
	res := MergeResult{Action: a, Merged: []actions.PullRequest{}}
	if a.Status.Approval == nil || a.Status.Approval.ReviewID == "" {
		a, err := t.askApproval(ctx, a, ToolMergeAction)
		if err != nil {
			return nil, err
		}
		res.Action = a
		res.Message = fmt.Sprintf("action %s waits for the team's approval: the review is posted now (%s in %s); nothing is merged before it.", a.Name, a.Status.Approval.ReviewID, a.Status.Approval.Channel)
		return res, nil
	}
	err := t.approvals.Result(ctx, a.Status.Approval.ReviewID, fmt.Sprintf("%s asked to merge; the action still waits for the team's decision.", a.Spec.Actor.Login), "")
	switch {
	case err == nil:
		res.Message = fmt.Sprintf("action %s waits for the team's approval (review %s in %s); nothing is merged before it.", a.Name, a.Status.Approval.ReviewID, a.Status.Approval.Channel)
	case errors.Is(err, approvals.ErrGone):
		t.d.Log.Info("action_review_gone", identity.LogAttr(ctx), "action", a.Name, "review", a.Status.Approval.ReviewID)
		a, err := t.askApproval(ctx, a, ToolMergeAction)
		if err != nil {
			return nil, err
		}
		res.Action = a
		res.Message = fmt.Sprintf("action %s waits for the team's approval: the gateway no longer held its review, so it is re-posted (%s in %s).", a.Name, a.Status.Approval.ReviewID, a.Status.Approval.Channel)
	default:
		return nil, fmt.Errorf("%s: action %s waits for the team's approval, and the gateway could not be reached to confirm its review: %w", ToolMergeAction, a.Name, err)
	}
	return res, nil
}

// reviewNotRequired is the approval's reason on an action that needs no review.
const reviewNotRequired = "every target is a test installation: no Team review, the merge is told to the team's standup channel"

// requestApproval is the commit's last step: the review posted, or — every
// target a test installation and the governance unchanged — recorded as not
// required and the action ready to merge, nothing posted until the merge
// tells the standup channel.
func (t *Tools) requestApproval(ctx context.Context, a *actions.Action, tool string, test bool) (*actions.Action, error) {
	latest, err := t.d.Actions.Get(ctx, a.Name)
	if err != nil {
		return nil, err
	}
	if err := commitActive(latest); err != nil {
		return nil, err
	}
	*a = *latest
	// A governance change is never one person's: the review stands on test
	// installations too, whatever the caller says.
	if !test || len(actions.GovernanceOf(a)) > 0 {
		return t.askApproval(ctx, a, tool)
	}
	status := a.Status
	approval := *approvalOf(&status)
	approval.Decision, approval.Reason, approval.At = actions.DecisionNotRequired, reviewNotRequired, now()
	status.Approval = &approval
	actions.ReadyToMerge(&status)
	out, err := t.d.Actions.UpdateStatus(ctx, a, status)
	if err != nil {
		return nil, fmt.Errorf("%s: action %s needs no review and could not record it: %w", tool, a.Name, err)
	}
	t.d.Log.Info("action_review_not_required", identity.LogAttr(ctx), "action", out.Name)
	return out, nil
}

// standupRefusal refuses a commit on test installations alone while no
// standup channel is configured: the merge would be told to no one.
func (t *Tools) standupRefusal(tool string, test bool) error {
	if test && t.approvals.Config().StandupChannel == "" {
		return fmt.Errorf("%s: an action on test installations alone needs no review and is told to the team's standup channel, and none is configured (chart approvals.standupChannel): nothing is committed", tool)
	}
	return nil
}

// tellStandup tells the team's standup channel of m, the merge of a stage
// of an action that needs no review, in one sentence with the pull
// requests; the answer's note when it could not (the merge stands).
func (t *Tools) tellStandup(ctx context.Context, a *actions.Action, m stageMerge) string {
	n := approvals.Notice{Text: standupText(a, m)}
	for _, pr := range m.pullRequests {
		n.PullRequests = append(n.PullRequests, pr.URL)
	}
	receipt, err := t.approvals.Notice(ctx, n)
	if err != nil {
		t.d.Log.Info("action_standup_not_told", "action", a.Name, "stage", m.stage, "error", err.Error())
		return fmt.Sprintf("(The team's standup channel could not be told: %v.)", err)
	}
	t.d.Log.Info("action_standup_told", "action", a.Name, "stage", m.stage, "channel", receipt.Channel, "ts", receipt.TS)
	return ""
}

// stageMerge is one stage's merge: by whom, which stage, its pull requests.
type stageMerge struct {
	by, stage    string
	pullRequests []actions.PullRequest
}

// standupText is the standup notice: who did what where, why and what
// changed. Both kinds, enable and reconcile, take -d for the past.
func standupText(a *actions.Action, m stageMerge) string {
	return fmt.Sprintf("*%s* %sd *%s* on *%s*.", m.by, a.Spec.Kind, a.CapabilityOf(m.stage), m.stage) +
		whyAndWhat(a, "What changed", []string{m.stage})
}

// appliedText is the Account Engineers' notice once the change is applied on
// a customer installation: who did what where, whose customer, why and what
// changed.
func appliedText(a *actions.Action, installation string) string {
	return fmt.Sprintf("*%s* %sd *%s* on *%s* (account engineer %s): the change is applied and verified.", a.Spec.Actor.Login, a.Spec.Kind, a.CapabilityOf(installation), installation, a.Spec.AccountEngineerOf[installation]) +
		whyAndWhat(a, "What changed", []string{installation})
}

// tellApplied tells the Account Engineers' channel, once, that the change of
// stage i is applied: the stage just reached enabled on a customer
// installation. It records the notice on the stage; a notice that could not
// be posted is logged and tried again at the next read that sees the stage
// enabled.
func (t *Tools) tellApplied(ctx context.Context, a *actions.Action, status *actions.Status, i int) {
	st := &status.Rollout.Installations[i]
	if _, customer := a.Spec.AccountEngineerOf[st.Name]; !customer || st.State != actions.StateEnabled || st.NoticedAt != nil || t.approvals == nil {
		return
	}
	n := approvals.Notice{Text: appliedText(a, st.Name)}
	for _, k := range a.StagePullRequests(st.Name) {
		n.PullRequests = append(n.PullRequests, status.PullRequests[k].URL)
	}
	receipt, err := t.approvals.Applied(ctx, n)
	if err != nil {
		t.d.Log.Info("action_applied_not_told", "action", a.Name, "installation", st.Name, "error", err.Error())
		return
	}
	st.NoticedAt = now()
	t.d.Log.Info("action_applied_told", "action", a.Name, "installation", st.Name, "channel", receipt.Channel, "ts", receipt.TS)
}

// askApproval posts the action's review to the team's channel and records
// the receipt on the Action. The Account Engineers' channel is not asked:
// it is told once the change is applied on a customer installation.
func (t *Tools) askApproval(ctx context.Context, a *actions.Action, tool string) (*actions.Action, error) {
	if t.approvals == nil {
		return nil, fmt.Errorf("%s: no approval channel is configured (chart approvals.gatewayURL); action %s cannot be approved and nothing is merged", tool, a.Name)
	}
	review := approvals.Review{Actor: a.Spec.Actor.Email, Text: reviewText(a), Summary: reviewSummary(a),
		Approve: approvals.Tool{Tool: musterTool(ToolApproveAction), Arguments: map[string]any{ArgAction: a.Name}},
		Deny:    &approvals.Tool{Tool: musterTool(ToolDenyAction), Arguments: map[string]any{ArgAction: a.Name}}}
	for _, pr := range a.Status.PullRequests {
		review.PullRequests = append(review.PullRequests, pr.URL)
	}
	receipt, err := t.approvals.Post(ctx, review)
	if err != nil {
		return nil, fmt.Errorf("%s: the review of action %s could not be posted: %w", tool, a.Name, err)
	}
	status := a.Status
	approval := *approvalOf(&status)
	approval.Channel, approval.ReviewID, approval.PostedAt = receipt.Channel, receipt.ID, now()
	status.Approval = &approval
	a, err = t.d.Actions.UpdateStatus(ctx, a, status)
	if err != nil {
		return nil, fmt.Errorf("%s: the review of action %s is posted (%s) and the action could not record it: %w", tool, a.Name, receipt.ID, err)
	}
	t.d.Log.Info("action_review_posted", identity.LogAttr(ctx), "action", a.Name, "review", receipt.ID, "channel", receipt.Channel)
	return a, nil
}

// postResult posts text into the review's thread; the answer's note when it
// could not (the record stands, the thread is telemetry).
func (t *Tools) postResult(ctx context.Context, a *actions.Action, text string) string {
	return t.postOutcome(ctx, a, text, "")
}

// postOutcome is postResult that, with an outcome, also closes the review
// nobody decided: the change went ahead or failed without it.
func (t *Tools) postOutcome(ctx context.Context, a *actions.Action, text, outcome string) string {
	if t.approvals == nil || a.Status.Approval == nil || a.Status.Approval.ReviewID == "" {
		return ""
	}
	post := func() error { return t.approvals.Result(ctx, a.Status.Approval.ReviewID, text, "") }
	if outcome != "" {
		post = func() error { return t.approvals.Close(ctx, a.Status.Approval.ReviewID, text, outcome) }
	}
	if err := post(); err != nil {
		t.d.Log.Info("action_result_not_posted", "action", a.Name, "review", a.Status.Approval.ReviewID, "error", err.Error())
		return fmt.Sprintf("(The review's thread could not be told: %v.)", err)
	}
	t.d.Log.Info("action_result_posted", "action", a.Name, "review", a.Status.Approval.ReviewID)
	return ""
}

// capabilitiesOn names a's definitions with the installations each renders,
// in the order of a's installations: "*cluster-mcp-servers* on *alder*" or,
// for a wave that renders some with their own, "*agent-platform* on
// *hazel* and *cluster-mcp-servers* on *alder*, *birch*".
func capabilitiesOn(a *actions.Action) string {
	names, on := byCapability(a)
	parts := make([]string, 0, len(names))
	for _, c := range names {
		parts = append(parts, fmt.Sprintf("*%s* on *%s*", c, strings.Join(on[c], ", ")))
	}
	return strings.Join(parts, " and ")
}

// capabilitiesCounted is capabilitiesOn with each capability's installations
// counted rather than named.
func capabilitiesCounted(a *actions.Action) string {
	names, on := byCapability(a)
	parts := make([]string, 0, len(names))
	for _, c := range names {
		parts = append(parts, fmt.Sprintf("*%s* on %s", c, installationCount(len(on[c]))))
	}
	return strings.Join(parts, " and ")
}

// byCapability groups the action's installations by the capability each
// gets, the capabilities in the order they first appear.
func byCapability(a *actions.Action) ([]string, map[string][]string) {
	var names []string
	on := map[string][]string{}
	for _, n := range a.Spec.Installations {
		c := a.CapabilityOf(n)
		if _, ok := on[c]; !ok {
			names = append(names, c)
		}
		on[c] = append(on[c], n)
	}
	return names, on
}

func installationCount(n int) string {
	if n == 1 {
		return "1 installation"
	}
	return fmt.Sprintf("%d installations", n)
}

// reviewText is the review's mrkdwn, what a teammate judges the action by
// from Slack alone: who asks to do what on which installation (whose
// customer), why — the actor's reason — and what changes, a line per
// component from the action's comparison (versions, values keys, rotated
// credentials). The pull requests are the review's links and carry the
// change in full; never a value.
func reviewText(a *actions.Action) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*%s* asks to %s %s", a.Spec.Actor.Login, a.Spec.Kind, capabilitiesOn(a))
	if a.Spec.Customer {
		if len(a.Spec.Installations) > 1 {
			b.WriteString(" (customer installations among them")
		} else {
			b.WriteString(" (a customer installation")
		}
		if n := len(a.Spec.AccountEngineers); n > 0 {
			b.WriteString("; account engineer")
			if n > 1 {
				b.WriteString("s")
			}
			b.WriteString(" " + strings.Join(a.Spec.AccountEngineers, ", "))
		}
		b.WriteString(")")
	}
	if len(a.Spec.Installations) > 1 {
		b.WriteString(" (a wave, in this order)")
	}
	b.WriteString(skippedClause(a.Spec.Skipped))
	b.WriteString(".")
	b.WriteString(governanceText(a))
	b.WriteString(whyAndWhat(a, "What changes", a.Spec.Installations))
	return b.String()
}

// reviewSummary is the review in one line, what the channel keeps once the
// review is decided: who, what, where. A wave too long for one line is
// counted instead of named.
func reviewSummary(a *actions.Action) string {
	for _, what := range []string{capabilitiesOn(a), capabilitiesCounted(a)} {
		if line := fmt.Sprintf("*%s* to %s %s", a.Spec.Actor.Login, a.Spec.Kind, what); utf8.RuneCountInString(line) <= approvals.SummaryMax {
			return line
		}
	}
	return fmt.Sprintf("*%s* to %s %s", a.Spec.Actor.Login, a.Spec.Kind, installationCount(len(a.Spec.Installations)))
}

// whatMax bounds the what-changes lines of one message: Slack takes 3000
// characters a section, and the header and the reason come first.
const whatMax = 2200

// whyAndWhat is the reason as a quote and, under heading, the change of each
// of installations a line per component — once for all when every
// installation changes alike, else per installation — cut at whatMax with
// the rest counted. Empty parts are left out.
func whyAndWhat(a *actions.Action, heading string, installations []string) string {
	var b strings.Builder
	if a.Spec.Reason != "" {
		b.WriteString("\n>*Why:* " + strings.ReplaceAll(a.Spec.Reason, "\n", "\n>"))
	}
	type group struct {
		title string
		lines []string
	}
	var groups []group
	same := len(installations) > 1
	for _, n := range installations[min(1, len(installations)):] {
		same = same && slices.Equal(a.Spec.Changes[n], a.Spec.Changes[installations[0]])
	}
	switch {
	case len(installations) == 1 || same:
		title := "*" + heading + "*"
		if same {
			title = "*" + heading + " on each*"
		}
		groups = append(groups, group{title, a.Spec.Changes[installations[0]]})
	default:
		for _, n := range installations {
			groups = append(groups, group{"*" + heading + " on " + n + "*", a.Spec.Changes[n]})
		}
	}
	used, left := 0, 0
	for _, g := range groups {
		if len(g.lines) == 0 {
			continue
		}
		if used > whatMax {
			left += len(g.lines)
			continue
		}
		b.WriteString("\n" + g.title)
		used += len(g.title)
		for _, l := range g.lines {
			if used+len(l) > whatMax {
				left++
				continue
			}
			b.WriteString("\n• " + l)
			used += len(l) + 3
		}
	}
	if left > 0 {
		fmt.Fprintf(&b, "\n• … %d more; the pull requests carry the full change", left)
	}
	return b.String()
}

// changeSummary is the plan's change in one clause: the running components
// it switches off first (the dry run's warning), files by change, the
// generated secrets by name and the rotations, the ones on request apart from
// the ones a file to write forced — the Action's spec.change.
func changeSummary(p plan.Installation) string {
	parts := []string{}
	if w := p.SwitchOff.Warning(); w != "" {
		parts = append(parts, w)
	}
	for _, c := range []plan.Change{plan.ChangeCreate, plan.ChangeUpdate, plan.ChangeDelete} {
		if n := p.Diff[c]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d file(s) to %s", n, c))
		}
	}
	if len(p.GeneratedSecrets) > 0 {
		names := make([]string, 0, len(p.GeneratedSecrets))
		for _, g := range p.GeneratedSecrets {
			names = append(names, g.Name)
		}
		parts = append(parts, "generated secrets "+strings.Join(names, ", "))
	}
	requested, forced := p.Rotations()
	if len(requested) > 0 {
		parts = append(parts, "rotates on request "+strings.Join(requested, ", ")+" (a new value over the one on record; both sides roll)")
	}
	if len(forced) > 0 {
		parts = append(parts, "rotates "+strings.Join(forced, ", ")+" (a new value over the one on record; both sides roll)")
	}
	return strings.Join(parts, ", ")
}

func approvalOf(s *actions.Status) *actions.Approval {
	if s.Approval == nil {
		return &actions.Approval{}
	}
	return s.Approval
}

// commitPR is the pull request as gitops-commit addresses it, from the record.
func commitPR(pr actions.PullRequest) (forge.PullRequest, error) {
	owner, repo, err := gh.SplitRepo(pr.Repository)
	if err != nil {
		return forge.PullRequest{}, err
	}
	return forge.PullRequest{Repository: provenance.Repository{Owner: owner, Name: repo}, Number: pr.Number, URL: pr.URL, Head: pr.Head, HeadSHA: pr.HeadSHA}, nil
}

func prLinks(prs []actions.PullRequest) string {
	names := make([]string, 0, len(prs))
	for _, pr := range prs {
		names = append(names, fmt.Sprintf("<%s|%s#%d>", pr.URL, pr.Repository, pr.Number))
	}
	return strings.Join(names, ", ")
}
