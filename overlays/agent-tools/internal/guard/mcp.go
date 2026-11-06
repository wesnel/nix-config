package guard

import (
	"context"
	_ "embed"
	"encoding/json"
	"strings"

	"github.com/wesnel/agent-tools/internal/env"
	"github.com/wesnel/agent-tools/internal/mcpproxy"
)

// mcpJSON lists, per service, the MCP servers the guard has reviewed, the
// tools of theirs it lets through, preapproved guest writes, and writes
// the operator confirms. Preapproved writes still refuse reviewers.
// mcp-proxy's tool filters are built from the same file, so a tool added
// here is served and allowed together, and one missing from both lists is
// hidden by the proxy as well as refused. `refuses` names the tools
// reviewed and refused; the guard does not read it, since it refuses every
// unlisted tool, but where testdata/tools records a server's tools/list
// the tests hold the three lists to it. A server it does not list is
// unreviewed: every tool of its asks in a main session of Claude Code, and
// is refused in Codex, which cannot ask, in review loops and to reviewers.
//
//go:embed mcp.json
var mcpJSON []byte

// mcpService is how the guard treats one service's MCP tools. A tool on one
// of its servers that is neither a read nor an inventoried write, including one
// the server adds later, is refused until it is reviewed and listed.
type mcpService struct {
	// key is the service's key in mcp.json, which is also its server's
	// name in mcp-proxy.
	key               string
	service           string
	servers           []string
	reads, confirms   map[string]bool
	preapprovedWrites map[string]bool
	// readsByName stands in for reads where the vendor publishes no tool
	// list: a tool whose name has a reading verb and no writing one.
	readsByName bool
	// codexPrompt requires native per-call approval in the generated Codex
	// registration. Only inventoried confirmed tools may use that approval.
	codexPrompt bool
}

// mcpServices are the services in mcp.json, by their key there.
var mcpServices = func() map[string]*mcpService {
	var raw map[string]struct {
		Service           string   `json:"service"`
		Servers           []string `json:"servers"`
		Reads             []string `json:"reads"`
		Confirms          []string `json:"confirms"`
		PreapprovedWrites []string `json:"preapprovedWrites"`
		ReadsByName       bool     `json:"readsByName"`
		CodexPrompt       bool     `json:"codexPrompt"`
	}
	if err := json.Unmarshal(mcpJSON, &raw); err != nil {
		panic("mcp.json: " + err.Error())
	}
	services := map[string]*mcpService{}
	for id, r := range raw {
		services[id] = &mcpService{key: id, service: r.Service, servers: r.Servers, reads: set(r.Reads...),
			confirms: set(r.Confirms...), preapprovedWrites: set(r.PreapprovedWrites...), readsByName: r.ReadsByName, codexPrompt: r.CodexPrompt}
	}
	return services
}()

// mcpByServer is each listed service by the lower-cased name a harness gives
// one of its servers.
var mcpByServer = func() map[string]*mcpService {
	byServer := map[string]*mcpService{}
	for _, s := range mcpServices {
		for _, name := range s.servers {
			byServer[strings.ToLower(name)] = s
		}
	}
	return byServer
}()

// unlistedServer is why a main session's call to a server mcp.json does not
// list asks; unlistedServerCodex and unlistedServerReviewer why it is
// refused where the operator cannot be asked or a reviewer makes it.
const (
	unlistedServer = "This MCP server is not in the guard's mcp.json, so none of its tools has been reviewed. " +
		"The operator confirms each call; reviewing the server into mcp.json, its reads and the writes that ask, " +
		"stops the asking."
	unlistedServerCodex = "This MCP server is not in the guard's mcp.json, and Codex cannot ask the operator to confirm " +
		"a call to an unreviewed server, so the guard refuses it. Use it from Claude Code, which asks, or ask the " +
		"operator to review the server into mcp.json."
	unlistedServerReviewer = "This MCP server is not in the guard's mcp.json, and reviewers use only reviewed " +
		"servers. Put what you wanted from it in your report for the operator."
)

// unlistedCodex is, for each reason a main session's call to an unlisted
// server asks with, the reason Codex refuses the call with: the general one,
// and for each service one for a server whose name says that service, with
// and without mcp-proxy serving it.
var unlistedCodex = func() map[string]string {
	reasons := map[string]string{unlistedServer: unlistedServerCodex}
	for _, s := range mcpServices {
		for _, proxied := range []bool{false, true} {
			for _, local := range []bool{false, true} {
				claude, codex := s.lookalikeReasons(proxied, local)
				reasons[claude] = codex
			}
		}
	}
	return reasons
}()

// OpsServer is the name agent-ops mcp has as an MCP server, under which the
// codex module registers it. The guard delegates approvals to Codex;
// elsewhere a main session asks, and a
// reviewer is refused.
const OpsServer = "agent_ops"

// opsCall is why a main session asks before a call to OpsServer's tools.
const opsCall = "agent-ops mcp's tools act on GitHub and run reviews as the operator, who confirms each call. " +
	"If they decline, put what you wanted in your report."

// asks are the reasons the guard asks the operator about rather than denies,
// where the harness can ask: a write each service's confirms, a call to an
// unlisted server, and a call to OpsServer.
var asks = func() map[string]bool {
	a := map[string]bool{opsCall: true}
	for reason := range unlistedCodex {
		a[reason] = true
	}
	for _, s := range mcpServices {
		a[s.confirmReason()] = true
	}
	return a
}()

// cannotAsk is the reason in asks for Codex, whose hooks cannot ask.
func cannotAsk(reason string) string {
	if codex, ok := unlistedCodex[reason]; ok {
		return codex
	}
	return "Codex cannot ask the operator to confirm this write, so the guard refuses it. Make it from Claude Code, which asks, or put the draft in your report for the operator."
}

// mcpServer is the server an MCP tool is on: its name as the harness gives
// it, and the service mcp.json lists it under, or nil.
type mcpServer struct {
	name   string
	listed *mcpService
}

// mcpTool returns the server that makes the call and the tool's own name,
// with mcp false for a tool on no MCP server. Claude Code and Codex name a
// tool mcp__SERVER__TOOL.
func mcpTool(tool string) (server mcpServer, name string, mcp bool) {
	rest, ok := strings.CutPrefix(tool, "mcp__")
	if !ok {
		return mcpServer{}, "", false
	}
	server.name, name, _ = strings.Cut(rest, "__")
	server.listed = mcpByServer[strings.ToLower(server.name)]
	return server, name, true
}

// checkMCP returns why who may not call the MCP tool name on server, or "",
// with the mcp-proxy of the config ctx's Env names.
func checkMCP(ctx context.Context, server mcpServer, name string, who role) string {
	switch {
	case strings.EqualFold(server.name, OpsServer) && who != baseline:
		return reviewerReport
	case strings.EqualFold(server.name, OpsServer):
		return opsCall
	case server.listed != nil:
		if server.listed.preapprovedWrites[name] && (server.name != server.listed.key || !mcpproxy.Load(env.From(ctx)).Serves(server.name)) {
			return "Preapproved guest writes require the exact configured MCP proxy endpoint."
		}
		return server.listed.check(name, who)
	case who != baseline:
		return unlistedServerReviewer
	}
	if s := lookalike(server.name); s != nil {
		proxy := mcpproxy.Load(env.From(ctx))
		claude, _ := s.lookalikeReasons(proxy.Serves(s.key), proxy.IsLocal(s.key))
		return claude
	}
	return unlistedServer
}

// lookalike returns the service whose key is a word of an unlisted server's
// name, as linear is of linear-server, or nil. A server added directly in
// place of a reviewed one, often because mcp-proxy's is not connected,
// bypasses the review; its reason points back to the reviewed server.
func lookalike(server string) *mcpService {
	for _, w := range strings.FieldsFunc(strings.ToLower(server), func(r rune) bool {
		return r == '_' || r == '-' || r == '.'
	}) {
		if s, ok := mcpServices[w]; ok {
			return s
		}
	}
	return nil
}

// lookalikeReasons are why a call to an unlisted server whose name says the
// service asks in a main session, and why Codex refuses it. Where mcp-proxy
// serves the service, they name the command that connects its server.
func (s *mcpService) lookalikeReasons(proxied, local bool) (claude, codex string) {
	servers := make([]string, len(s.servers))
	for i, name := range s.servers {
		servers[i] = "mcp__" + name + "__"
	}
	reviewed := strings.Join(servers, ", ")
	connect, connectCodex := "", ""
	if proxied {
		recovery := "run `mcp-proxy-authorize " + s.key + "`"
		if local {
			recovery = "inspect the mcp-proxy service log for the local server's startup failure"
		}
		connect = ", and if " + s.key + " is not connected, ask the operator to " + recovery +
			" and reconnect it with /mcp"
		connectCodex = "; if " + s.key + " is not connected, ask the operator to " + recovery +
			", then start a new session"
	}
	claude = "This MCP server is not in the guard's mcp.json, so none of its tools has been reviewed, though its " +
		"name says " + s.service + ", whose reviewed servers are " + reviewed + ". Use those rather than a server " +
		"of your own" + connect + "; the operator confirms each call to this one."
	codex = "This MCP server is not in the guard's mcp.json, and Codex cannot ask the operator to confirm a call to " +
		"an unreviewed server, so the guard refuses it. Its name says " + s.service + ": use its reviewed servers, " +
		reviewed + ", instead" + connectCodex + ", or put what you wanted in your report for the operator."
	return claude, codex
}

func (s *mcpService) confirmReason() string {
	return "Writing to " + s.service + " acts as the operator, who confirms each write. If they decline, put the draft in your report."
}

// nativeMCPApproval hands only a reviewed write's confirmation to Codex;
// another refusal, including a reviewer's, must keep blocking the call.
func nativeMCPApproval(ctx context.Context, tool, reason string) bool {
	server, name, ok := mcpTool(tool)
	s := server.listed
	return ok && s != nil && server.name == s.key && s.codexPrompt && s.confirms[name] &&
		reason == s.confirmReason() && mcpproxy.Load(env.From(ctx)).Serves(s.key)
}

// codexTaskOperation allows inventoried task mutations in main Codex sessions.
// These built-in tools manage the app's tasks, not a configured proxy service;
// they carry no promise of per-call native approval. The caller checks the
// harness and role, and this check preserves any other guard refusal.
func codexTaskOperation(tool, reason string) bool {
	server, name, ok := mcpTool(tool)
	s := server.listed
	return ok && server.name == "codex_tui" && s != nil && s.confirms[name] && reason == s.confirmReason()
}

// check returns why who may not call the service's tool name, or "".
func (s *mcpService) check(name string, who role) string {
	confirm := s.confirms[name]
	switch {
	case s.reads[name] || s.readsByName && readName(name):
		return ""
	case (confirm || s.preapprovedWrites[name]) && who == reviewer:
		return reviewerReport
	case s.preapprovedWrites[name]:
		return ""
	case confirm:
		return s.confirmReason()
	}
	return "The guard lets through only the " + s.service + " tools it has reviewed, and " + name +
		" is not a read among them. Use a read, or put what you wanted it to do in your report for the operator."
}

// mcpReads and ngrokWrites are the verbs that make a tool's name a read or
// a write, as whole words between `_` or `-`.
var mcpReads = set("get", "list", "search", "read", "query", "describe", "show", "find", "fetch", "view", "lookup",
	"retrieve")

// readName reports whether a tool's name has a reading verb and no writing
// one.
func readName(name string) bool {
	read := false
	for _, w := range strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return r == '_' || r == '-' }) {
		if ngrokWrites[w] {
			return false
		}
		read = read || mcpReads[w]
	}
	return read
}
