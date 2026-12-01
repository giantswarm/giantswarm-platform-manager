package tools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/giantswarm/giantswarm-platform-manager/internal/gh"
	"github.com/giantswarm/giantswarm-platform-manager/internal/identity"
	"github.com/giantswarm/giantswarm-platform-manager/internal/installations"
	"github.com/giantswarm/giantswarm-platform-manager/internal/plan"
	"github.com/giantswarm/giantswarm-platform-manager/internal/verify"
)

// The capability tools' own arguments.
const (
	ArgInstallation = "installation"
	ArgCapability   = "capability"
	ArgInputs       = "inputs"
	ArgContent      = "content"
	// ArgRotate names the generated values to rotate on request.
	ArgRotate = "rotate"
	// ArgForceJoin lets a commit proceed over what the plan takes off an
	// installation's muster.
	ArgForceJoin = "forceJoin"
	// ArgForceSwitchOff lets a commit proceed over the components the plan
	// switches off of what runs on an installation (the dry run's warning).
	ArgForceSwitchOff = "forceSwitchOff"
	// ArgKeep names the files a disable keeps.
	ArgKeep = "keep"
)

// CapabilityResult is the dry run of enable_capability and
// reconcile_capability: the plan per installation, the pull requests in
// dependency order over the set, the installations skipped and the order
// the wave would roll out in.
type CapabilityResult struct {
	Caller     string `json:"caller"`
	Tool       string `json:"tool"`
	Capability string `json:"capability"`
	Hub        string `json:"hub"`
	DryRun     bool   `json:"dryRun"`
	// RenderedBy is what rendered the plans: the deployed manager, or
	// platformctl --local.
	RenderedBy verify.RenderedBy `json:"renderedBy"`
	// Order is the wave's rollout order: Giant Swarm's test installations,
	// the hub, then the customers' installations.
	Order         []string           `json:"order"`
	Installations []DryRun           `json:"installations"`
	PullRequests  []plan.PullRequest `json:"pullRequests"`
	Skipped       []Skipped          `json:"skipped"`
	// Commit says what mode commit does with this plan.
	Commit string `json:"commit"`
}

// planned is what the render leaves behind for the commit: the caller's
// client, the hub, the reports and the effective inputs per installation.
type planned struct {
	c                 *gh.Client
	hub               installations.Installation
	byName            map[string]installations.Installation
	reports           map[string]installations.Report
	inputs            map[string]map[string]any
	planInstallations map[string]bool
	// defs are the definitions that render installations of the set other
	// than the set's own, by name (DryRun.Capability).
	defs map[string]installations.Capability
	// inspect reads the report of an installation outside the set, as the
	// caller; nil where only the set's reports are known.
	inspect func(ctx context.Context, name string) installations.Report
}

// report is installation's report: the set's, else read once as the caller
// (inspect) and kept. One that could not be read whole is the error: what is
// on record there cannot be told.
func (env *planned) report(ctx context.Context, name string) (installations.Report, error) {
	r, ok := env.reports[name]
	if !ok {
		if env.inspect == nil {
			return installations.Report{}, fmt.Errorf("%s is not among the installations read", name)
		}
		r = env.inspect(ctx, name)
		env.reports[name] = r
	}
	if !r.Readable {
		return installations.Report{}, fmt.Errorf("%s could not be read: %s", name, strings.Join(r.Errors, "; "))
	}
	return r, nil
}

// defOf is the definition that renders installation in env's set: its own
// where the set renders it with another, def otherwise.
func (env *planned) defOf(installation string, def installations.Capability) installations.Capability {
	if d, ok := env.defs[installation]; ok {
		return d
	}
	return def
}

// commitNext says what mode commit does with a dry run, word for word.
const commitNext = `mode "commit" with installation (one installation) opens the pull requests above as you, in this order, and records the Action on the hub in pending approval (ready to merge when every target is a test installation: no Team review); reconcile_capability with installations (a set) is one wave: one action, one approval, the pull requests per installation, merged one installation after the other in the order above, each verified before the next; ` +
	`secrets carries the values of suppliedSecrets by field, and no value leaves the encrypted files`

// Skipped is an installation of the set the dry run did not render, and why.
type Skipped struct {
	Name   string   `json:"name"`
	Reason string   `json:"reason"`
	Errors []string `json:"errors,omitempty"`
}

// The reasons an installation of a set is skipped.
const (
	SkippedNotEnabled     = "not enabled"
	SkippedUnreadable     = "unreadable"
	SkippedNoRepositories = "no repositories on record"
)

// capabilityArgDescription describes the capability argument of the write
// tools and the verify: every registered definition.
const capabilityArgDescription = `The capability (default agent-platform); get_info lists the definitions and their input schemas.`

// inputsArgDescription describes the inputs argument of the write tools and
// the verify: the person's layer over the record and the read-back.
const inputsArgDescription = `Your typed inputs of the definition (get_info lists the schema), laid over its defaults and what is on record. An unknown key is refused. No secrets.`

// stringItems is the schema of an array-of-strings argument.
func stringItems() map[string]any { return map[string]any{"type": "string"} }

func capabilityOptions() []mcp.ToolOption {
	return []mcp.ToolOption{
		mcp.WithString(ArgInstallation, mcp.Description("The one installation to render, by name: a fresh enable, or the changes to one on record. The answer says why a commit would be refused.")),
		mcp.WithArray(ArgInstallations, mcp.Description("The set to render (empty, with no installation: every one): each plan rolled up to what differs. Without the capability: skipped."), mcp.Items(stringItems())),
		mcp.WithArray(ArgOrder, mcp.Description("The set's rollout order when not the default (test installations, the hub, the customers): every installation exactly once."), mcp.Items(stringItems())),
		mcp.WithString(ArgCapability, mcp.Description(capabilityArgDescription), mcp.Enum(installations.CapabilityNames()...)),
		mcp.WithObject(ArgInputs, mcp.Description(inputsArgDescription)),
		mcp.WithBoolean(ArgContent, mcp.Description("Include each file's rendered and recorded content (default: true for one installation, false for a set). Above 1 MiB is refused.")),
		mcp.WithObject(ArgSecrets, mcp.Description("mode commit only: the values the plan's suppliedSecrets name: <field> for every installation of a set, <installation>/<field> for one.")),
		mcp.WithArray(ArgRotate, mcp.Description(rotateArgDescription), mcp.Items(stringItems())),
		mcp.WithBoolean(ArgForceJoin, mcp.Description(forceJoinArgDescription)),
		mcp.WithBoolean(ArgForceSwitchOff, mcp.Description(forceSwitchOffArgDescription)),
		mcp.WithString(ArgReason, mcp.Description(reasonArgDescription)),
	}
}

// forceJoinArgDescription describes the forceJoin argument of the write
// tools: the way past the join refusal.
const forceJoinArgDescription = `Only after a commit refused for the join: proceed although the reconcile takes servers, providers or redirects off an installation's muster.`

// forceSwitchOffArgDescription describes the forceSwitchOff argument of the
// write tools: the way past the switch-off refusal.
const forceSwitchOffArgDescription = `Only after a commit refused for the switch-off: proceed although the reconcile switches off components running on an installation.`

// reasonArgDescription describes the reason argument of the write tools.
const reasonArgDescription = `mode commit only, required: why, in a sentence a teammate judges the change by; the team's review and the pull requests show it.`

// rotateArgDescription describes the rotate argument of the write tools.
const rotateArgDescription = `Generated values to rotate, by name as the plan lists them. Every other value of a rewritten file rotates with it; their workloads restart.`

func (t *Tools) enableCapabilityTool() WriteTool {
	return WriteTool{Name: ToolEnableCapability,
		Summary: "Enable a platform capability on an installation: the plan of files, pull requests and secrets a commit writes.",
		Details: "A set renders only the installations that have it on record, as " + ToolReconcileCapability + " does. Dry-run first: the plan names the files, the pull requests in order, the generated secrets, the Dex clients, the secrets you supply and the customer's actions. No secret value ever appears in a dry run.",
		Options: capabilityOptions(),
		DryRun: func(ctx context.Context, args map[string]any) (any, error) {
			return t.capabilityDryRun(ctx, ToolEnableCapability, args)
		},
		Commit: func(ctx context.Context, args map[string]any) (any, error) {
			return t.capabilityCommit(ctx, ToolEnableCapability, args)
		}}
}

func (t *Tools) reconcileCapabilityTool() WriteTool {
	return WriteTool{Name: ToolReconcileCapability,
		Summary: "Reconcile a capability over the installations that have it (empty: all): " + ToolEnableCapability + "'s plan, per installation.",
		Details: "A plan whose files are all unchanged means the installation matches the definition. Installations without the capability are skipped and listed; a fresh enable is " + ToolEnableCapability + ". " +
			"A deleted-file removal deletes a file; a plan lists what Flux does not prune (checklist), a commit records it.",
		Options: capabilityOptions(),
		DryRun: func(ctx context.Context, args map[string]any) (any, error) {
			return t.capabilityDryRun(ctx, ToolReconcileCapability, args)
		},
		Commit: func(ctx context.Context, args map[string]any) (any, error) {
			return t.capabilityCommit(ctx, ToolReconcileCapability, args)
		}}
}

// capabilityDryRun is the dry run of both tools: the plan, and nothing else.
func (t *Tools) capabilityDryRun(ctx context.Context, tool string, args map[string]any) (any, error) {
	out, _, err := t.capabilityPlan(ctx, tool, args)
	if err != nil {
		return nil, err
	}
	if !wholeArg(args) {
		for i, e := range out.Installations {
			out.Installations[i] = rolledUp(e)
		}
	}
	t.d.Log.Info(tool, identity.LogAttr(ctx), "dryRun", true, "installations", len(out.Installations), "skipped", len(out.Skipped), "pullRequests", len(out.PullRequests))
	return out, nil
}

// capabilityPlan is the render of both tools over one installation or a set,
// every read as the caller: the dry run's answer, and what a commit of it
// needs.
func (t *Tools) capabilityPlan(ctx context.Context, tool string, args map[string]any) (*CapabilityResult, *planned, error) {
	token, ok := identity.TokenFromContext(ctx)
	if !ok {
		return nil, nil, errors.New(tool + " needs a caller: the request carried no GitHub user token to read the registry and the installations' repositories as; " + identity.SignIn)
	}
	def, err := capabilityArg(args)
	if err != nil {
		return nil, nil, err
	}
	one, _ := args[ArgInstallation].(string)
	set := stringSlice(args[ArgInstallations])
	if one == "" && tool == ToolEnableCapability && len(set) == 0 {
		return nil, nil, fmt.Errorf("%s needs %s (one installation) or %s (a set)", tool, ArgInstallation, ArgInstallations)
	}
	inputs, _ := args[ArgInputs].(map[string]any)
	rotate := rotateArg(args)
	force := forces{join: boolArg(args, ArgForceJoin), switchOff: boolArg(args, ArgForceSwitchOff)}
	whole := wholeArg(args)
	content := contentArg(args, whole)

	c, err := t.person(token)
	if err != nil {
		return nil, nil, err
	}
	reg, err := t.registry(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	wanted := set
	if one != "" {
		wanted = append([]string{one}, set...)
	}
	selected, err := reg.Select(wanted, "")
	if err != nil {
		return nil, nil, err
	}
	hub, _ := reg.Find(reg.Hub)
	byName := map[string]installations.Installation{}
	for _, inst := range reg.Installations {
		byName[inst.Name] = inst
	}
	caps := installations.Capabilities()
	reports := reg.InspectAll(ctx, c, selected, caps, installations.Full)
	out := CapabilityResult{Caller: identity.Caller(ctx), Tool: tool, Capability: def.Name, Hub: reg.Hub, DryRun: true, RenderedBy: t.renderedBy(),
		Order: []string{}, Installations: []DryRun{}, PullRequests: []plan.PullRequest{}, Skipped: []Skipped{}, Commit: commitNext}
	env := &planned{c: c, hub: hub, byName: byName, reports: map[string]installations.Report{}, inputs: map[string]map[string]any{}, defs: map[string]installations.Capability{}}
	env.inspect = func(ctx context.Context, name string) installations.Report {
		inst, ok := reg.Find(name)
		if !ok {
			return installations.Report{Installation: installations.Installation{Name: name}, Errors: []string{"not in the registry"}}
		}
		return reg.InspectAll(ctx, c, []installations.Installation{inst}, caps, installations.Full)[0]
	}
	env.planInstallations = map[string]bool{}
	for _, report := range reports {
		if _, skip := skipped(report, def.Name, report.Name == one); !skip {
			env.planInstallations[report.Name] = true
		}
	}
	ordered := waveOrder(reports, hub)
	byPlan := map[string]DryRun{}
	skips := map[string]Skipped{}
	for _, r := range ordered {
		env.reports[r.Name] = r
		if skip, ok := skipped(r, def.Name, r.Name == one); ok {
			skips[r.Name] = skip
			continue
		}
		res, err := t.compare(ctx, env, r, def, inputs, content, rotate, force, true)
		if err != nil {
			return nil, nil, err
		}
		byPlan[r.Name] = dryRun(res)
	}
	// A skipped installation named in the set that runs the other definition
	// of the MCP servers, and that a plan defers a pair with, is rendered
	// with its own definition: ShareDraws then draws the pair once for both
	// sides instead of each side deferring its half.
	drawn := map[string]installations.Capability{}
	for _, p := range byPlan {
		for _, d := range p.DeferredPairs {
			if _, ok := skips[d.Installation]; !ok || !slices.Contains(set, d.Installation) {
				continue
			}
			if other, ok := serversCapability(env.reports[d.Installation], def); ok {
				drawn[d.Installation] = other
			}
		}
	}
	if len(drawn) > 0 && len(inputs) > 0 {
		names := make([]string, 0, len(drawn))
		for _, n := range slices.Sorted(maps.Keys(drawn)) {
			names = append(names, n+" ("+drawn[n].Name+")")
		}
		return nil, nil, fmt.Errorf("%s: the set renders %s with its own definition, to draw the values it shares with the others once; %s are %s's alone — reconcile the set without them, or each installation alone", tool, strings.Join(names, ", "), ArgInputs, def.Name)
	}
	for n, other := range drawn {
		delete(skips, n)
		env.planInstallations[n] = true
		env.defs[n] = other
	}
	for _, r := range ordered {
		other, own := drawn[r.Name]
		p, rendered := byPlan[r.Name]
		if !own && (!rendered || !defersWith(p, drawn)) {
			continue
		}
		with := def
		if own {
			with = other
		}
		res, err := t.compare(ctx, env, r, with, inputs, content, rotate, force, true)
		if err != nil {
			return nil, nil, err
		}
		e := dryRun(res)
		if own {
			e.Capability = with.Name
		}
		byPlan[r.Name] = e
	}
	for _, r := range ordered {
		if p, ok := byPlan[r.Name]; ok {
			out.Installations = append(out.Installations, p)
			out.Order = append(out.Order, r.Name)
		} else if skip, ok := skips[r.Name]; ok {
			out.Skipped = append(out.Skipped, skip)
		}
	}
	if err := applyOrder(&out, stringSlice(args[ArgOrder])); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", tool, err)
	}
	// A value two installations of the set create both sides of is drawn
	// once for the wave: the plans are settled against each other, and the
	// commit refusal of each plan that changed is read again.
	ps := make([]*plan.Installation, len(out.Installations))
	for i := range out.Installations {
		ps[i] = &out.Installations[i].Installation
	}
	changed := plan.ShareDraws(ps)
	// A registration URI one plan's patch takes off and another's puts on
	// moves between the two: both sides say so.
	plan.MoveRedirectURIs(ps)
	for i := range out.Installations {
		e := &out.Installations[i]
		// A set is the wave's shape: a plan that moves a side of a pair
		// carries the wave's vault copy, the pair's values only, and its
		// commit refusal is read with it.
		if one == "" {
			e.VaultCopies = e.WaveVaultCopies()
		}
		if (slices.Contains(changed, e.Name) || len(e.VaultCopies) > 0) && e.Refused == "" && len(e.MissingInputs) == 0 {
			e.CommitRefused = commitRefusal(e.Installation, env.reports[e.Name].Record)
		}
		// The governance a commit of the plan changes, against what the last
		// reviewed action left: the dry run names it, and a record changed
		// outside the manager, before anyone commits.
		if content && e.Refused == "" && env.defOf(e.Name, def).Name == installations.AgentPlatform {
			e.Governance, _, e.GovernanceRecord = t.governanceChange(ctx, e.Installation)
		}
	}
	if unknown := unknownRotations(rotate, out.Installations); len(unknown) > 0 {
		where := "no plan of the set lists"
		if whole {
			where = "the plan of " + one + " does not list"
		}
		return nil, nil, fmt.Errorf("%s: %s names %s, which %s as a generated value: a name is the plan's generatedSecrets[].name and carries its installation (<installation>-muster-valkey-password); nothing is rotated or committed", tool, ArgRotate, strings.Join(unknown, ", "), where)
	}
	out.PullRequests = plan.PullRequests(plans(out.Installations), byName, hub)
	return &out, env, nil
}

// rotateArg is the rotate argument, each name once, sorted.
func rotateArg(args map[string]any) []string {
	names := stringSlice(args[ArgRotate])
	slices.Sort(names)
	return slices.Compact(names)
}

// unknownRotations are the names of rotate (rotateArg) no rendered plan among
// entries lists as a generated value: a name applies to each
// installation whose plan lists it, so one no plan lists is a typo or another
// installation's. A plan the definition refused lists none and takes no part;
// with none rendered nothing is unknown — the refusals say why.
func unknownRotations(rotate []string, entries []DryRun) []string {
	listed := map[string]bool{}
	rendered := false
	for _, e := range entries {
		if e.Refused != "" {
			continue
		}
		rendered = true
		for _, g := range e.GeneratedSecrets {
			listed[g.Name] = true
		}
	}
	var unknown []string
	for _, n := range rotate {
		if rendered && !listed[n] {
			unknown = append(unknown, n)
		}
	}
	return unknown
}

// wholeArg says whether args name one installation alone, the plan in full;
// a set — two or more, the whole registry, one named next to a set — is the
// wave's shape, its answer rolled up.
func wholeArg(args map[string]any) bool {
	one, _ := args[ArgInstallation].(string)
	return one != "" && len(stringSlice(args[ArgInstallations])) == 0
}

// contentArg says whether the files' content is answered: as asked, else
// for one installation's plan and not for a set's.
func contentArg(args map[string]any, whole bool) bool {
	if v, ok := args[ArgContent].(bool); ok {
		return v
	}
	return whole
}

// capabilityArg is the definition named in args, agent-platform by default,
// from the registry; a name the registry does not know is refused with the
// registry's names.
func capabilityArg(args map[string]any) (installations.Capability, error) {
	capability, _ := args[ArgCapability].(string)
	if capability == "" {
		capability = installations.AgentPlatform
	}
	def, ok := installations.FindCapability(capability)
	if !ok {
		return installations.Capability{}, fmt.Errorf("capability %q is not known: the definitions are %s", capability, strings.Join(installations.CapabilityNames(), ", "))
	}
	return def, nil
}

// readAs reads a repository file as the caller c stands for.
func readAs(c *gh.Client) plan.Reader {
	return func(ctx context.Context, repository, path string) (string, error) {
		owner, repo, err := gh.SplitRepo(repository)
		if err != nil {
			return "", err
		}
		return gh.ReadFile(ctx, c, owner, repo, path)
	}
}

// registry loads the registry as the caller, naming the App requirement on a
// refusal.
func (t *Tools) registry(ctx context.Context, c *gh.Client) (*installations.Registry, error) {
	reg, err := installations.Load(ctx, c, t.d.Registry)
	if err != nil && (errors.Is(err, gh.ErrNotFound) || errors.Is(err, gh.ErrForbidden)) {
		err = fmt.Errorf("%w — the registry is read as you through the App %s: the App must be installed on the repository (contents: read) and you must be able to read it", err, ToolPrefix)
	}
	return reg, err
}

// serversCapability is the definition that runs r's MCP servers where it is
// not def and def is the other one: the agent platform where it is on
// record, cluster-mcp-servers otherwise. The two render the same servers and
// the two sides of the values a hub shares with its targets.
func serversCapability(r installations.Report, def installations.Capability) (installations.Capability, bool) {
	if def.Name != installations.AgentPlatform && def.Name != installations.ClusterMCPServers {
		return installations.Capability{}, false
	}
	name := ""
	switch {
	case capabilityState(r, installations.AgentPlatform).OnRecord():
		name = installations.AgentPlatform
	case capabilityState(r, installations.ClusterMCPServers).OnRecord():
		name = installations.ClusterMCPServers
	}
	if name == "" || name == def.Name {
		return installations.Capability{}, false
	}
	return installations.FindCapability(name)
}

// defersWith says whether p defers a pair with one of drawn.
func defersWith(p DryRun, drawn map[string]installations.Capability) bool {
	return slices.ContainsFunc(p.DeferredPairs, func(d plan.DeferredPair) bool {
		_, ok := drawn[d.Installation]
		return ok
	})
}

// skipped says whether r is left out of the set: an installation named as
// the one installation never is; otherwise one unreadable, without
// repositories or without the capability on record is, with the reason — a
// wave reconciles what is on record and never enables.
func skipped(r installations.Report, capability string, named bool) (Skipped, bool) {
	switch {
	case !r.Repositories.Known():
		return Skipped{Name: r.Name, Reason: SkippedNoRepositories, Errors: r.Errors}, true
	case !r.Readable || r.Record == nil:
		return Skipped{Name: r.Name, Reason: SkippedUnreadable, Errors: r.Errors}, true
	case !named && !capabilityState(r, capability).OnRecord():
		return Skipped{Name: r.Name, Reason: SkippedNotEnabled}, true
	}
	return Skipped{}, false
}

// mergeInputs are the comparison's inputs, in layers: the schema's
// defaults, the facts on record the schema names under installation and the
// inputs the definition derives from the record beyond them (RecordInputs),
// what the definition reads back from the files on record (read as the caller,
// a portal file at the portal host's, an installation a read-back names
// resolved among the registry's), and
// the person's typed inputs over it all. A read-back lays over the record
// only for a person input; a registry input's read-back is answered next
// to the fact and never laid over — the fact on record stands. The second
// answer names everything read back, by dotted input key. What the schema
// requires and no layer holds, the definition names in its refusal.
func mergeInputs(ctx context.Context, def installations.Capability, r installations.Report, read installations.Reader, typed map[string]any, registry map[string]installations.Installation) (map[string]any, map[string]any, error) {
	merged, err := def.Defaults()
	if err != nil {
		return nil, nil, err
	}
	facts, err := def.Facts(r.Facts())
	if err != nil {
		return nil, nil, err
	}
	merged[installations.InputsInstallation] = facts
	if def.RecordInputs != nil {
		record, err := def.RecordInputs(ctx, r, read)
		if err != nil {
			return nil, nil, err
		}
		overlay(merged, record)
	}
	known := make([]installations.Installation, 0, len(registry))
	for _, inst := range registry {
		known = append(known, inst)
	}
	back, err := def.ReadBack(ctx, read, r.Installation, r.PortalHost(), known)
	if err != nil {
		return nil, nil, err
	}
	person, err := def.PersonInputs()
	if err != nil {
		return nil, nil, err
	}
	for k, v := range back {
		if slices.Contains(person, k) {
			setInput(merged, strings.Split(k, "."), v)
		}
	}
	if v, ok := typed[installations.InputsInstallation]; ok {
		if _, isMap := v.(map[string]any); !isMap {
			return nil, nil, fmt.Errorf("%s.installation must be an object of installation facts", ArgInputs)
		}
	}
	overlay(merged, typed, person...)
	return merged, back, nil
}

// overlay merges object sections and replaces schema input leaves and
// non-object values. Inputs are dotted paths relative to base.
func overlay(base, over map[string]any, inputs ...string) {
	for k, v := range over {
		if ov, ok := v.(map[string]any); ok && !slices.Contains(inputs, k) {
			if bv, ok := base[k].(map[string]any); ok {
				var nestedInputs []string
				for _, input := range inputs {
					if nested, ok := strings.CutPrefix(input, k+"."); ok {
						nestedInputs = append(nestedInputs, nested)
					}
				}
				overlay(bv, ov, nestedInputs...)
				continue
			}
		}
		base[k] = v
	}
}

// setInput puts v at path in doc, creating the mappings on the way.
func setInput(doc map[string]any, path []string, v any) {
	for _, k := range path[:len(path)-1] {
		next, ok := doc[k].(map[string]any)
		if !ok {
			next = map[string]any{}
			doc[k] = next
		}
		doc = next
	}
	doc[path[len(path)-1]] = v
}

// waveOrder sorts the reports into the wave's order (D8): Giant Swarm's own
// test installations (installations.TestInstallation), the hub, then the
// customers' installations, by name within each group.
func waveOrder(reports []installations.Report, hub installations.Installation) []installations.Report {
	group := func(r installations.Report) int {
		switch {
		case installations.TestInstallation(r.Name, r.Customer, hub):
			return 0
		case r.Name == hub.Name:
			return 1
		}
		return 2
	}
	out := slices.Clone(reports)
	sort.SliceStable(out, func(i, j int) bool {
		gi, gj := group(out[i]), group(out[j])
		if gi != gj {
			return gi < gj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func capabilityState(r installations.Report, capability string) installations.State {
	for _, cs := range r.Capabilities {
		if cs.Name == capability {
			return cs.State
		}
	}
	return installations.StateUnknown
}

func stringSlice(v any) []string {
	items, _ := v.([]any)
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}
