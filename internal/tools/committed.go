package tools

import (
	"context"
	"errors"
	"slices"

	"github.com/giantswarm/giantswarm-platform-manager/internal/actions"
	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/verify"
)

// The render of an action's commit is not this manager's render: the record
// keeps the inputs, not the files the commit wrote, and a later manager
// renders the same inputs otherwise (a key renamed, a value changed). What
// the commit wrote is on record in the repositories, at the stage's merge:
// the live verify holds the installation against that file, so a value the
// commit wrote that the render no longer carries reads out of date, never
// drift.

// readCommitted gives opts the values file stage installation of a's merges
// left on record (committedValues), read as the person on the call with
// their GitHub token: the live drift checks read a value the commit wrote,
// where the render differs, as out of date. own says opts renders a's own
// inputs on record, so a leaf an input drives reads so too. Nothing is given
// where the stage has no merge on record or none holds the file.
func (t *Tools) readCommitted(ctx context.Context, tool string, opts *verify.LiveOptions, a *actions.Action, status actions.Status, installation string, own bool) error {
	c, err := t.gitHubAs(ctx, tool)
	if err != nil {
		return err
	}
	content, err := committedValues(ctx, c, opts.Definition, a, status, installation)
	if err != nil || content == "" {
		return err
	}
	opts.Committed, opts.CommittedBy, opts.OwnInputs = verify.ValuesLeaves(content), a.Name, own
	return nil
}

// committedValues is the capability's values file as stage installation's
// merges left it on record, read as the person c acts as, the newest merge
// first: the file a merged pull request of the stage wrote (changesValues),
// else the file at a merge commit of the stage in a repository that holds
// it — what the installation runs once Flux applied the stage. "" when no
// merge of the stage is on record with its commit, or none holds the file.
func committedValues(ctx context.Context, c *gh.Client, def installations.Capability, a *actions.Action, status actions.Status, installation string) (string, error) {
	current := *a
	current.Status = status
	var merged []actions.PullRequest
	for _, k := range newestMergeFirst(status.PullRequests, mergedPRs(&current, installation)) {
		if pr := status.PullRequests[k]; pr.MergeCommit != "" {
			merged = append(merged, pr)
		}
	}
	for _, pr := range merged {
		_, after, err := changesValues(ctx, c, def, installation, pr)
		if err != nil {
			return "", err
		}
		if after != "" {
			return after, nil
		}
	}
	path := "installations/" + installation + verify.ValuesSuffix(def.Name)
	for _, pr := range merged {
		owner, repo, err := gh.SplitRepo(pr.Repository)
		if err != nil {
			return "", err
		}
		content, err := gh.ReadFileAt(ctx, c, owner, repo, path, pr.MergeCommit)
		if errors.Is(err, gh.ErrNotFound) {
			continue
		}
		return content, err
	}
	return "", nil
}

// newestMergeFirst orders idx, indexes of prs, by their merge, the newest
// first; one without a merge time keeps its place.
func newestMergeFirst(prs []actions.PullRequest, idx []int) []int {
	slices.SortStableFunc(idx, func(left, right int) int {
		a, b := prs[left].MergedAt, prs[right].MergedAt
		if a == nil || b == nil {
			return 0
		}
		return b.Compare(*a)
	})
	return idx
}
