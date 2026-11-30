package agentplatform

import (
	"fmt"

	"github.com/Masterminds/semver/v3"

	"github.com/giantswarm/giantswarm-platform-manager/render"
)

// The portal's workload identity for muster (portalWorkloadToken.enabled).
// muster takes a person's inline approval decision, and a sign-in handoff
// ticket request, from the portal only with the portal backend's own
// projected ServiceAccount token (audience muster) beside the person's, and
// only from a ServiceAccount bound to its Role muster-approval-decider. The
// meta chart wires both only for a portal it deploys itself
// (components.backstage); a portal the customer-portal definition renders is
// a release of its own, so this definition wires it:
//
//   - the configmap patch binds muster-approval-decider to the portal's
//     ServiceAccount (muster.rbac.approvalDecider.subjects);
//   - the Component's values have the portal's chart project the token and
//     name it in muster.workloadTokenFile (backstage.musterWorkloadToken, an
//     object key, so it merges with the portal's own values).
//
// Off by default. Either half alone decides nothing: a token without the
// binding fails muster's access review, a binding without a token sends
// none. The token is valid on the cluster its ServiceAccount lives in only,
// so the portal must run on this installation.

// PortalWorkloadTokenChart is the first portal chart that takes
// backstage.musterWorkloadToken (giantswarm/backstage's tool-approval work).
// UNSET until that release exists: an earlier chart's schema refuses the key
// and the portal's HelmRelease fails, so while it is unset the input is
// refused (fail closed). Set it to the release once it is cut; tests set it
// to exercise the render.
var PortalWorkloadTokenChart = ""

const (
	// inputPortalWorkloadToken is the input, by its schema path.
	inputPortalWorkloadToken = "portalWorkloadToken.enabled"
	// portalServiceAccount is the portal's ServiceAccount, the chart's name
	// in the portal's namespace.
	portalServiceAccount = "backstage"
)

// portalWorkloadToken says whether the platform wires the portal's workload
// identity for muster; checkPortalWorkloadToken has refused it where it
// cannot hold.
func (in *Input) portalWorkloadToken() bool { return in.PortalWorkloadToken }

// approvalDecider is muster.rbac.approvalDecider: the portal's ServiceAccount
// alone.
func (in *Input) approvalDecider() render.Map {
	return render.Map{e("subjects", []render.Map{{e("kind", "ServiceAccount"), e("name", portalServiceAccount), e("namespace", backstageNamespace)}})}
}

// checkPortalWorkloadToken refuses the input where it cannot hold: while no
// meta chart and muster release carry muster-approval-decider
// (GovernanceChart unset, the same tool-approval releases), off the 4 chart
// line, under a hold of either below them, without a portal running on this
// installation, and while the portal's chart line admits no chart that
// projects the token (PortalWorkloadTokenChart unset or above its line).
func (in *Input) checkPortalWorkloadToken() error {
	if !in.portalWorkloadToken() {
		return nil
	}
	if GovernanceChart == "" {
		return refuse(fmt.Sprintf("%s needs the meta chart and muster releases that ship muster's approval-decider Role, and none is released yet", describe(inputPortalWorkloadToken)))
	}
	if in.Installation.ChartLine != lineFour {
		return in.refuseOffLineFour(inputPortalWorkloadToken)
	}
	if !holdAdmits(in.Versions.Chart, GovernanceChart) {
		return refuse(fmt.Sprintf("%s needs the meta chart %s or later, and %s holds it at %s; move or lift the hold first", describe(inputPortalWorkloadToken), GovernanceChart, describe("versions.chart"), in.Versions.Chart))
	}
	if hold := in.Versions.Components[componentMuster]; hold != "" && (GovernanceMuster == "" || !floorAtLeast(hold, GovernanceMuster)) {
		return refuse(fmt.Sprintf("%s needs the muster release that ships its approval-decider Role, and %s holds muster at %s, whose chart refuses the binding; move or lift the hold first", describe(inputPortalWorkloadToken), describe("versions.components.muster"), hold))
	}
	p := in.hostedPortal()
	if p == nil || p.Installation != in.Installation.Name {
		return refuse(fmt.Sprintf("%s binds the portal's ServiceAccount in %s's own cluster, and no portal runs on %s: the token is valid only where its ServiceAccount lives", describe(inputPortalWorkloadToken), in.Installation.Name, in.Installation.Name))
	}
	if PortalWorkloadTokenChart == "" || !portalChartAdmits(p.ChartLine, semver.MustParse(PortalWorkloadTokenChart)) {
		floor := PortalWorkloadTokenChart
		if floor == "" {
			floor = "the release that projects the token (not released yet)"
		}
		return refuse(fmt.Sprintf("%s needs the portal chart %s or later, and the portal %s runs the chart line %q; move the portal's chart line first", describe(inputPortalWorkloadToken), floor, p.Domain, p.ChartLine))
	}
	return nil
}
