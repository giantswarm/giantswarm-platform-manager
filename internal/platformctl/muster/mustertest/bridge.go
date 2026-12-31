// Package mustertest is muster's bridge as a test double. `muster agent
// --mcp-server` exposes muster's meta tools only — call_tool, list_tools, … —
// and the aggregator's tools (the manager's x_<server>_<tool>, muster's
// core_*) are reached through call_tool {name, arguments}, which answers the
// tool's own result as one JSON document. A client that calls an aggregator
// tool by its name on the bridge is told the tool does not exist, as muster's
// bridge tells it.
package mustertest

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/giantswarm/giantswarm-platform-manager/internal/plan"
	"github.com/giantswarm/giantswarm-platform-manager/internal/tools"
	"github.com/giantswarm/giantswarm-platform-manager/internal/verify"
)

// Tool answers one aggregator tool; ctx is the request's, carrying whatever
// the HTTP layer put there (the bearer, in a fake behind a listener). A Tool
// that answers nil is a call the bridge gives up on: call_tool answers
// BridgeDeadline, the bridge's own refusal, not an envelope.
type Tool func(ctx context.Context, args map[string]any) *mcp.CallToolResult

// BridgeDeadline is call_tool's answer when the bridge's own call timeout
// ran out, worded as muster's bridge words it.
const BridgeDeadline = "Meta-tool execution failed: tool call failed: transport error: context deadline exceeded"

// Answers of the fake manager, for tests to compare against.
const (
	// Info is get_info's document.
	Info = `{"version": "0.7.0"}`
	// Refusal is list_installations' refusal.
	Refusal = "list_installations needs a caller"
	// LoginURL is the sign-in core_auth_login offers for a server not
	// connected yet.
	LoginURL = "https://example.test/login"
	// Caller and Hub are the fake manager's answers to who asks and where;
	// LiveCaller is who verify_installation says the reads ran as.
	Caller     = "admin"
	Hub        = "hub"
	LiveCaller = "admin@example.test"
	// FileContent is the rendered content of the one file every dry run
	// plans per installation, answered when content is asked for (the
	// manager's default for one installation, not for a set).
	FileContent = "kagent:\n  enabled: true\n"
	// Oversized is an installation whose one file's content alone is above
	// the manager's answer limit: a dry run with content over it is the
	// manager's refusal, never an answer.
	Oversized = "oversized"
)

// Registry is every installation of the fake manager's registry, in wave
// order: what the empty set (installations: []) selects.
var Registry = []string{Hub, "lab", "hazel"}

// Bridge is an in-process bridge over the aggregator tools given by their
// aggregator names.
func Bridge(aggregator map[string]Tool, opts ...mcpserver.ServerOption) *mcpserver.MCPServer {
	return BridgeRecording(aggregator, nil, opts...)
}

// BridgeRecording is Bridge with every call_tool request's arguments
// appended to calls as they arrived, the bridge's own included. opts
// configure the bridge's MCP server.
func BridgeRecording(aggregator map[string]Tool, calls *[]map[string]any, opts ...mcpserver.ServerOption) *mcpserver.MCPServer {
	s := mcpserver.NewMCPServer("muster", "test", opts...)
	s.AddTool(mcp.NewTool("call_tool",
		mcp.WithString("name", mcp.Required()),
		mcp.WithObject("arguments"),
		mcp.WithNumber("timeout"),
	), callTool(aggregator, calls))
	s.AddTool(mcp.NewTool("list_tools"), toolList(aggregator))
	s.AddTool(mcp.NewTool("filter_tools", mcp.WithString("pattern")), toolList(aggregator))
	return s
}

// toolList is list_tools, and filter_tools with its glob pattern: the
// aggregator's tool names as one JSON document.
func toolList(aggregator map[string]Tool) mcpserver.ToolHandlerFunc {
	return func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		pattern := req.GetString("pattern", "*")
		names := make([]map[string]string, 0, len(aggregator))
		for name := range aggregator {
			if ok, _ := path.Match(pattern, name); ok {
				names = append(names, map[string]string{"name": name})
			}
		}
		doc, err := json.Marshal(map[string]any{"tools": names})
		if err != nil {
			return nil, err
		}
		// muster's bridge appends its own notice after the list.
		return mcp.NewToolResultText(string(doc) + "\n\n" + BridgeNotice), nil
	}
}

// BridgeNotice is the text muster's bridge appends after a tool list.
const BridgeNotice = "Use call_tool to run one of these tools."

// callTool is muster's call_tool: the named tool's result as one JSON
// document, the outer isError following the tool's; a name the aggregator
// does not have answers as that tool's error, "tool not found".
func callTool(aggregator map[string]Tool, calls *[]map[string]any) mcpserver.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if calls != nil {
			*calls = append(*calls, req.GetArguments())
		}
		name := req.GetString("name", "")
		args, _ := req.GetArguments()["arguments"].(map[string]any)
		var res *mcp.CallToolResult
		if tool, ok := aggregator[name]; ok {
			res = tool(ctx, args)
		} else {
			// muster answers a tool its aggregator lacks as that tool's error.
			res = mcp.NewToolResultError("Tool execution failed: tool not found: " + name)
		}
		if res == nil {
			return mcp.NewToolResultError(BridgeDeadline), nil
		}
		content := make([]map[string]string, 0, len(res.Content))
		for _, c := range res.Content {
			if t, ok := mcp.AsTextContent(c); ok {
				content = append(content, map[string]string{"type": "text", "text": t.Text})
			}
		}
		doc, err := json.Marshal(map[string]any{"isError": res.IsError, "content": content, "structuredContent": res.StructuredContent})
		if err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{IsError: res.IsError, Content: []mcp.Content{mcp.NewTextContent(string(doc))}}, nil
	}
}

// Manager is the aggregator as a person sees it: the manager's tools under
// x_<server>_ when connected, hidden when not, and core_auth_login answering
// the sign-in challenge in the latter case. The connected manager's
// enable_capability and verify_capability echo the installation, capability
// and dryRun they were called with; the capability tools answer each rotate
// name as a generated value rotating on request in the plan of the
// installation whose name it carries.
func Manager(connected bool) map[string]Tool {
	server := tools.ToolPrefix
	m := map[string]Tool{}
	if !connected {
		m["core_auth_login"] = func(context.Context, map[string]any) *mcp.CallToolResult {
			return &mcp.CallToolResult{
				Content:           []mcp.Content{mcp.NewTextContent("Authentication Required\n\nServer: " + server)},
				StructuredContent: map[string]any{"authUrl": LoginURL},
			}
		}
		return m
	}
	m["core_auth_login"] = func(context.Context, map[string]any) *mcp.CallToolResult {
		return mcp.NewToolResultText("Already authenticated to " + server)
	}
	m["x_"+server+"_"+tools.ToolGetInfo] = func(context.Context, map[string]any) *mcp.CallToolResult {
		return mcp.NewToolResultText(Info)
	}
	m["x_"+server+"_"+tools.ToolListInstallations] = func(context.Context, map[string]any) *mcp.CallToolResult {
		return mcp.NewToolResultError(Refusal)
	}
	m["x_"+server+"_"+tools.ToolEnableCapability] = func(_ context.Context, args map[string]any) *mcp.CallToolResult {
		dryRun, _ := args[tools.ArgDryRun].(bool)
		order := []string{str(args[tools.ArgInstallation])}
		return document(tools.CapabilityResult{
			Caller: Caller, Hub: Hub, Tool: tools.ToolEnableCapability,
			Capability: str(args[tools.ArgCapability]), DryRun: dryRun,
			Order: order, Installations: entries(order, content(args, true), strs(args[tools.ArgRotate])),
		})
	}
	m["x_"+server+"_"+tools.ToolReconcileCapability] = func(_ context.Context, args map[string]any) *mcp.CallToolResult {
		// The targets as sent: installation is one, installations a set, the
		// empty set every installation of the registry; a commit over a set
		// is the wave, over one the action.
		var order []string
		_, set := args[tools.ArgInstallations]
		switch {
		case str(args[tools.ArgInstallation]) != "":
			order = []string{str(args[tools.ArgInstallation])}
		case set:
			order = strs(args[tools.ArgInstallations])
			if len(order) == 0 {
				order = Registry
			}
		default:
			return mcp.NewToolResultError(tools.ToolReconcileCapability + " needs installation (one installation) or installations (a set)")
		}
		capability := str(args[tools.ArgCapability])
		rotate := strs(args[tools.ArgRotate])
		if str(args[tools.ArgMode]) != string(tools.ModeCommit) {
			return document(tools.CapabilityResult{Caller: Caller, Hub: Hub, Tool: tools.ToolReconcileCapability, Capability: capability, DryRun: true, Order: order, Installations: entries(order, content(args, !set), rotate)})
		}
		if set {
			return document(tools.WaveResult{Caller: Caller, Hub: Hub, Tool: tools.ToolReconcileCapability, Capability: capability, Order: order, Next: suppliedLengths(args[tools.ArgSecrets])})
		}
		return document(tools.CommitResult{Caller: Caller, Hub: Hub, Tool: tools.ToolReconcileCapability, Capability: capability, Installation: order[0], Plan: entries(order[:1], false, rotate)[0].Installation})
	}
	m["x_"+server+"_"+tools.ToolVerifyCapability] = func(_ context.Context, args map[string]any) *mcp.CallToolResult {
		return document(verify.Result{
			Caller: Caller, Hub: Hub,
			Installation: str(args[tools.ArgInstallation]), Capability: str(args[tools.ArgCapability]),
			State: "enabled", Inputs: verify.Inputs{Source: verify.SourceRecord},
		})
	}
	m["x_"+tools.ToolPrefix+"_"+tools.ToolVerifyInstallation] = func(_ context.Context, args map[string]any) *mcp.CallToolResult {
		return document(verify.Result{
			Caller:       LiveCaller,
			Installation: str(args[tools.ArgInstallation]), Capability: str(args[tools.ArgCapability]),
			State: "enabled", Inputs: verify.Inputs{Source: verify.SourceNone},
		})
	}
	return m
}

// suppliedLengths is the fake wave's account of the secrets it was sent:
// each key with its value's length, never the value.
func suppliedLengths(v any) string {
	secrets, _ := v.(map[string]any)
	if len(secrets) == 0 {
		return ""
	}
	keys := make([]string, 0, len(secrets))
	for k := range secrets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s (%d bytes)", k, len(str(secrets[k]))))
	}
	return "secrets: " + strings.Join(parts, ", ")
}

// content says whether a dry run answers the files' content: as asked, else
// the manager's default — for one installation's plan, not for a set's.
func content(args map[string]any, whole bool) bool {
	if v, ok := args[tools.ArgContent].(bool); ok {
		return v
	}
	return whole
}

// entries are the dry run's entries: one planned file per installation, its
// content when asked for; Oversized's content is above the answer limit. A
// name of rotate that carries the installation's name is a generated value of
// that file, rotating on request.
func entries(order []string, content bool, rotate []string) []tools.DryRun {
	out := make([]tools.DryRun, 0, len(order))
	for _, name := range order {
		f := plan.File{Repository: "acme/" + name + "-configs", Path: "installations/" + name + "/apps/agent-platform/configmap-values.yaml.patch", Change: plan.ChangeUpdate}
		if content {
			f.Content = FileContent
			if name == Oversized {
				f.Content = strings.Repeat("x", tools.AnswerLimit)
			}
		}
		id := f.Repository + ":" + f.Path
		generated := []plan.GeneratedSecret{}
		for _, r := range rotate {
			if strings.HasPrefix(r, name+"-") {
				generated = append(generated, plan.GeneratedSecret{Name: r, Kind: "alphanumeric", Length: 32, Files: []string{id}, FrozenIn: []string{id}, Rotates: true, ForcedBy: plan.ForcedByRequest})
			}
		}
		out = append(out, tools.DryRun{Installation: plan.Installation{Name: name, Files: []plan.File{f}, GeneratedSecrets: generated, Diff: map[plan.Change]int{plan.ChangeUpdate: 1}}})
	}
	return out
}

// document is a tool's JSON answer as the manager renders it, its answer
// limit included.
func document(v any) *mcp.CallToolResult {
	return tools.Answer(v, tools.ArgContent)
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func strs(v any) []string {
	items, _ := v.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, str(item))
	}
	return out
}
