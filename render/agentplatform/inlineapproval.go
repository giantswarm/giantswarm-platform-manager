package agentplatform

import (
	"fmt"
	"strings"

	"github.com/Masterminds/semver/v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The portal's inline tool approval (inlineApproval.enabled). muster takes a
// person's approval decision, and a sign-in handoff ticket request, from the
// portal only when three things hold: the person's token is of a client
// muster trusts with approvals (muster.approval.trustedClients), the portal
// backend's own projected ServiceAccount token (audience muster) comes with
// it, and that ServiceAccount is bound to muster's Role
// muster-approval-decider. The meta chart wires all three only for a portal
// it deploys itself (components.backstage); a portal of the customer-portal
// definition is a release of its own, so this definition wires them:
//
//   - the configmap patch names the portal's Dex client as the portal's own
//     (backstage.oidcClientId) and as muster's one trusted client
//     (muster.muster.approval.trustedClients), and binds
//     muster-approval-decider to the portal's ServiceAccount
//     (muster.rbac.approvalDecider.subjects);
//   - the Component's values have the portal's chart project the token and
//     name it in muster.workloadTokenFile (backstage.musterWorkloadToken, an
//     object key, so it merges with the portal's own values).
//
// Off by default. No part alone decides anything. The token is valid only
// in the cluster its ServiceAccount lives in, so inline approval works only
// for a portal running on the installation itself; any other portal opens
// muster's approval page instead.

// The releases the input needs, UNSET until they exist: an earlier chart
// refuses or ignores the keys, so while one is unset the input is refused
// (fail closed). Set each to its release once it is cut, a release candidate
// while only installations that follow release candidates should take the
// input (a stable-only installation is then refused); tests set them.
var (
	// InlineApprovalChart is the first stable meta chart that sets
	// agent-platform.muster.trustedClientsFloor: below it, or with the floor
	// unset, the meta chart fails the render of an own trustedClients list.
	InlineApprovalChart = "4.188.0"
	// InlineApprovalChartCandidate is the first meta chart release candidate
	// that sets it (giantswarm/agent-platform#1495, v4.188.0-rc.2), the floor
	// of an installation that follows release candidates; empty, the release
	// is that floor too. The meta chart renders the trusted client only from
	// its muster floor (agent-platform.muster.trustedClientsFloor) as well;
	// that needs no check of its own here: checkInlineApproval refuses a
	// muster hold it cannot read at or above InlineApprovalMuster, and the
	// meta chart's own muster range starts at that floor from 4.188.0-rc.2.
	InlineApprovalChartCandidate = "4.188.0-rc.2"
	// InlineApprovalMuster is that floor, the first muster that reviews the
	// portal's workload token and ships muster-approval-decider; an earlier
	// muster chart's schema refuses the binding.
	InlineApprovalMuster = "5.67.0"
	// PortalWorkloadTokenChart is the first portal chart that takes
	// backstage.musterWorkloadToken; an earlier chart's schema refuses it.
	PortalWorkloadTokenChart = "3.53.0" // #nosec G101 -- a chart version, not a credential
)

// inputInlineApproval is the input, by its schema path.
const inputInlineApproval = "inlineApproval.enabled"

// inlineApproval says whether the platform wires the portal's inline
// approval; checkInlineApproval has refused it where it cannot hold.
func (in *Input) inlineApproval() bool { return in.InlineApproval }

// ownPortal is the portal running on this installation, nil without one.
func (in *Input) ownPortal() *PortalRef {
	for i := range in.Installation.Portals {
		if p := &in.Installation.Portals[i]; p.Installation == in.Installation.Name {
			return p
		}
	}
	return nil
}

// inlineApprovalClient is the Dex client muster trusts with the portal's
// approvals: the own portal's client as the record reads it from the Dex
// patch, else the definition's portal client where this Dex carries it.
// Only the definition's client is trusted: its one use is the portals'
// sign-in (one redirect URI per portal, no other id registered under it),
// which a client registered by hand is not known to be. "" otherwise.
func (in *Input) inlineApprovalClient() string {
	p := in.ownPortal()
	if p == nil {
		return ""
	}
	id := p.ClientID
	if id == "" && in.portalClient() {
		id = render.PortalDexClientID
	}
	if id != render.PortalDexClientID {
		return ""
	}
	return id
}

// portalServiceAccount is the ServiceAccount the own portal's pods run as.
func (in *Input) portalServiceAccount() string {
	if p := in.ownPortal(); p != nil && p.ServiceAccount != "" {
		return p.ServiceAccount
	}
	return render.PortalServiceAccount
}

// approvalDecider is muster.rbac.approvalDecider: the own portal's
// ServiceAccount alone.
func (in *Input) approvalDecider() render.Map {
	return render.Map{e("subjects", []render.Map{{e("kind", "ServiceAccount"), e("name", in.portalServiceAccount()), e("namespace", backstageNamespace)}})}
}

// musterApproval is muster.muster.approval: the portal's client as the one
// trusted client.
func (in *Input) musterApproval() render.Map {
	return render.Map{e("trustedClients", []string{in.inlineApprovalClient()})}
}

// resolvable says whether a version source the installation resolves
// through takes a feature, and names the floor it was held to: the first
// release candidate that carries the feature (firstCandidate) where the
// installation follows release candidates (followsCandidates), the stable
// release that carries it (release) where it does not or where no candidate
// is named. It takes a floor that is a release candidate only where the
// installation follows release candidates, and only where the hold, if there
// is one, admits the floor.
func resolvable(firstCandidate, release, hold string, followsCandidates bool) (string, bool) {
	floor := release
	if followsCandidates && firstCandidate != "" {
		floor = firstCandidate
	}
	if semver.MustParse(floor).Prerelease() != "" && !followsCandidates {
		return floor, false
	}
	return floor, holdAdmits(hold, floor)
}

// candidate names a floor a source that follows stable releases only
// (followsCandidates false) cannot resolve: a release candidate.
func candidate(floor string, followsCandidates bool) string {
	if strings.Contains(floor, "-") && !followsCandidates {
		return ", a release candidate this installation, which follows stable releases only, does not resolve"
	}
	return ""
}

// checkInlineApproval refuses the input unless the installation resolves
// what it needs: the releases set, the 4 chart line, a meta chart at or
// above InlineApprovalChartCandidate where the installation follows release
// candidates and InlineApprovalChart where it does not, a muster this
// installation resolves to at or above InlineApprovalMuster (a release
// candidate only where it follows them, with or without a hold), a portal
// running on the installation whose client is the definition's portal
// client, and a portal chart line that resolves to the chart projecting the
// token (a release candidate only on a line that follows them).
func (in *Input) checkInlineApproval() error {
	if !in.inlineApproval() {
		return nil
	}
	if InlineApprovalChart == "" || InlineApprovalMuster == "" || PortalWorkloadTokenChart == "" {
		return refuse(fmt.Sprintf("%s needs the meta chart, muster and portal chart releases that carry the portal's inline approval, and not all are released yet", describe(inputInlineApproval)))
	}
	if in.Installation.ChartLine != lineFour {
		return in.refuseOffLineFour(inputInlineApproval)
	}
	if floor, ok := resolvable(InlineApprovalChartCandidate, InlineApprovalChart, in.Versions.Chart, in.ReleaseCandidates); !ok {
		return refuse(fmt.Sprintf("%s needs the meta chart %s or later%s, and this installation resolves the meta chart from %s; move or lift the hold, or wait for the stable release", describe(inputInlineApproval), floor, candidate(floor, in.ReleaseCandidates), orRange(in.Versions.Chart, in.chartSemver())))
	}
	hold := in.Versions.Components[componentMuster]
	if _, ok := resolvable("", InlineApprovalMuster, hold, in.ReleaseCandidates); !ok || (hold != "" && !floorAtLeast(hold, InlineApprovalMuster)) {
		return refuse(fmt.Sprintf("%s needs muster %s or later%s, below which the meta chart fails the render of the trusted client and muster's chart refuses the binding, and this installation resolves muster from %s; move or lift the hold, or wait for the stable release", describe(inputInlineApproval), InlineApprovalMuster, candidate(InlineApprovalMuster, in.ReleaseCandidates), orRange(hold, "the meta chart's range")))
	}
	p := in.ownPortal()
	if p == nil {
		return refuse(fmt.Sprintf("%s needs a portal running on %s itself: the portal's token is valid only in its own cluster, so a portal on another installation cannot decide here and opens muster's approval page instead", describe(inputInlineApproval), in.Installation.Name))
	}
	if in.inlineApprovalClient() == "" {
		return refuse(fmt.Sprintf("%s trusts the portal's Dex client with approvals, and the portal %s signs in through %q, not the definition's portal client %s, whose one use is the portals' sign-in; register the portal on %s first", describe(inputInlineApproval), p.Domain, p.ClientID, render.PortalDexClientID, render.PortalDexClientID))
	}
	line := p.ChartLine
	if !portalChartAdmits(line, semver.MustParse(PortalWorkloadTokenChart)) || candidate(PortalWorkloadTokenChart, render.ReleaseCandidates(line)) != "" {
		return refuse(fmt.Sprintf("%s needs the portal chart %s or later, and the portal %s follows the chart line %q, which does not resolve it; move the portal's chart line first", describe(inputInlineApproval), PortalWorkloadTokenChart, p.Domain, line))
	}
	return nil
}

// orRange is a hold, else the range it stands in for.
func orRange(hold, fallback string) string {
	if hold != "" {
		return "the hold " + hold
	}
	return fallback
}
