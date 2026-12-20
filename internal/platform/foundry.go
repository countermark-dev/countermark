// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/custom"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/foundry"
	"github.com/countermark-dev/countermark/internal/httplog"
	"github.com/countermark-dev/countermark/internal/model"
)

// A Microsoft Foundry agent:
//
//	agent:
//	  kind: foundry
//	  endpoint: https://<resource>.services.ai.azure.com/api/projects/<project>
//	  name: SalesAgent            # a prompt or hosted agent, or
//	  application: sales-app      # a published agent application
//	  version: "3"                # optional: pins a prompt agent's version
//	  protocol: responses         # or invocations, for a hosted agent
//	  body: { message: "{{question}}" }   # invocations only
//	  answer: $.reply.text                 # invocations only
//
// Right answers come from engine: and sources:, as for other agents you
// built. Sign-in is Microsoft Entra ID.
func init() {
	Register(config.KindFoundry, "Microsoft Foundry agent", openFoundry)
}

// FoundryEnv lets tests swap the sign-in and HTTP client.
var FoundryEnv = struct {
	Tokens entra.Tokens
	HTTP   *http.Client
	Sleep  func(ctx context.Context, d time.Duration) error
}{}

// The Fabric data agent tool (fabric_dataagent_preview). Microsoft's Fabric
// page (read 2026-12-10) says the tool "won't be supported" from November 6,
// 2026, and is replaced by the Fabric IQ tool (fabric_iq_preview, in
// preview). Neither page says whether agents that still use it keep
// working, so doctor says what its own question showed.
const (
	FabricTool        = "fabric_dataagent_preview"
	fabricToolGone    = "The agent uses the Fabric data agent tool. Microsoft stopped supporting it on November 6, 2026, and says to move to the Fabric IQ tool (fabric_iq_preview, in preview)."
	FabricToolWorks   = fabricToolGone + " It still answered the question below, but it may stop working without notice."
	FabricToolFailing = fabricToolGone + " The question below failed, which may be why."
)

// KeptAnswersNote is what doctor and run say when Foundry keeps test answers.
const KeptAnswersNote = "This agent keeps each test answer in your project for up to 60 days."

type foundrySettings struct {
	target                 foundry.Target
	invocations            bool
	body                   any
	answer, query          *custom.Path
	dialect, stream, label string
}

func foundryConfig(cfg *config.Config) (string, foundrySettings, error) {
	var s foundrySettings
	ep := firstSet(cfg.Agent.String("endpoint"), cfg.Agent.Workspace, os.Getenv("FOUNDRY_PROJECT_ENDPOINT"))
	if ep == "" {
		return "", s, &config.Error{What: "agent.endpoint is missing",
			Fix: "set it to the project endpoint from the Foundry portal, like https://<resource>.services.ai.azure.com/api/projects/<project>"}
	}
	x, err := config.Expand(ep)
	if err != nil {
		return "", s, &config.Error{What: "agent.endpoint: " + err.Error(), Fix: "set the environment variable"}
	}
	if ep, err = foundry.NormalizeEndpoint(x); err != nil {
		return "", s, &config.Error{What: "agent.endpoint " + err.Error(), Fix: "copy the project endpoint from the Foundry portal: https://<resource>.services.ai.azure.com/api/projects/<project>"}
	}
	t := foundry.Target{Agent: firstSet(cfg.Agent.Name, cfg.Agent.String("agent")), Version: cfg.Agent.String("version"), Application: cfg.Agent.String("application")}
	proto := strings.ToLower(cfg.Agent.String("protocol"))
	switch {
	case t.Application != "" && t.Agent != "":
		return "", s, &config.Error{What: "agent has both a name and an application", Fix: "keep name: for an agent in the project, or application: for a published agent application"}
	case t.Application == "" && t.Agent == "":
		return "", s, &config.Error{What: "agent.name is missing", Fix: "set it to the agent's name in the Foundry project, or set application: to a published agent application"}
	case t.Application != "":
		t.Route = foundry.RouteApplication
		if proto == "invocations" {
			return "", s, &config.Error{What: "agent applications answer over the Responses protocol", Fix: "remove protocol: invocations"}
		}
	case proto == "invocations":
		t.Route = foundry.RouteInvocations
		s.invocations = true
	case proto == "" || proto == "responses":
		// prompt or hosted: doctor and the first question look it up.
	default:
		return "", s, &config.Error{What: fmt.Sprintf("agent.protocol is %q", proto), Fix: "use responses (the default) or invocations"}
	}
	s.target = t
	s.body = cfg.Agent.Settings["body"]
	if s.invocations && !custom.HasPlaceholder(s.body) {
		return "", s, &config.Error{What: "agent.body doesn't put the question anywhere", Fix: `put {{question}} where the question goes, like body: { message: "{{question}}" }`}
	}
	if s.answer, err = pathSetting(cfg, "answer"); err != nil {
		return "", s, err
	}
	if s.query, err = pathSetting(cfg, "query"); err != nil {
		return "", s, err
	}
	if s.stream, err = streamSetting(cfg); err != nil {
		return "", s, err
	}
	s.dialect = strings.ToLower(cfg.Agent.String("dialect"))
	s.label = firstSet(t.Agent, t.Application)
	return ep, s, nil
}

func openFoundry(ctx context.Context, cfg *config.Config) (*Conn, error) {
	ep, s, err := foundryConfig(cfg)
	if err != nil {
		return nil, err
	}
	data, err := openData(ctx, cfg, "a Foundry agent")
	if err != nil {
		return nil, err
	}
	var cred *entra.Credential
	tokens := FoundryEnv.Tokens
	if tokens == nil {
		if cred, err = fabricCredential(cfg); err != nil {
			return nil, err
		}
		tokens = cred
	}
	c := &foundry.Client{Endpoint: ep, Tokens: tokens, HTTP: FoundryEnv.HTTP, Sleep: FoundryEnv.Sleep, UserAgent: UserAgent}
	if c.HTTP == nil && DebugLog != nil {
		c.HTTP = httplog.Client(DebugLog, 10*time.Minute, DebugFull)
	}
	a := &foundryAgent{c: c, s: s}
	conn := withData(data, "Microsoft Foundry agent",
		func(ctx context.Context, _ []model.Test) (model.AgentClient, error) {
			// Sign in once, before the first question. Inside a question,
			// the question's own time limit would cut the sign-in short,
			// and each question would start a sign-in of its own.
			if _, err := tokens.Token(ctx, entra.ScopeFoundry); err != nil {
				return nil, err
			}
			return a, nil
		},
		func(ctx context.Context) []Check { return foundryDoctor(ctx, a, cred) })
	conn.LeftBehind = func() string {
		if c.KeepsAnswers() {
			return KeptAnswersNote
		}
		return ""
	}
	return conn, nil
}

type foundryAgent struct {
	c *foundry.Client
	s foundrySettings

	once     sync.Mutex
	resolved bool
	kind     string
}

// route finds whether a named agent is a prompt or a hosted agent, once.
// If the agent can't be read, it's asked as a prompt agent: the project
// Responses API takes any agent by reference.
func (a *foundryAgent) route(ctx context.Context) foundry.Target {
	t := a.s.target
	if t.Route != "" {
		return t
	}
	a.once.Lock()
	defer a.once.Unlock()
	if !a.resolved {
		if ag, err := a.c.GetAgent(ctx, t.Agent); err == nil {
			latest := ag.Versions.Latest
			a.kind = latest.Definition.Kind
			a.resolved = true
			// A question to a prompt agent with read-only tools is safe to
			// send again after a dropped connection. The tools read here are
			// the latest version's, so a pinned older version doesn't count.
			a.c.AsksRepeatable.Store(a.kind == "prompt" && (t.Version == "" || t.Version == latest.Version) &&
				foundry.RepeatableTools(latest.Definition.ToolTypes()))
		} else if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			a.resolved = true
		}
	}
	if a.kind == "hosted" {
		t.Route = foundry.RouteHosted
		t.Version = ""
	} else {
		t.Route = foundry.RoutePrompt
	}
	return t
}

func (a *foundryAgent) Describe(ctx context.Context) (*model.AgentInfo, error) {
	return &model.AgentInfo{Kind: config.KindFoundry, Name: a.s.label, Platform: "Microsoft Foundry agent", Location: a.c.Endpoint}, nil
}

func (a *foundryAgent) Ask(ctx context.Context, question string) (*model.Reply, error) {
	if a.s.invocations {
		body, ct, err := custom.Body(a.s.body, question)
		if err != nil {
			return nil, err
		}
		events, err := a.c.Invoke(ctx, a.s.target.Agent, body, ct)
		if err != nil {
			return nil, err
		}
		r, err := custom.Reply(events, a.s.answer, a.s.query, a.s.stream, a.s.dialect)
		if err != nil {
			return nil, fmt.Errorf("%w. The reply starts: %s", err, custom.Snippet(events))
		}
		return r, nil
	}
	res, err := a.c.Ask(ctx, a.route(ctx), question)
	if err != nil {
		return nil, err
	}
	r := &model.Reply{Text: res.Text()}
	// The last query is the one the answer came from: agents often look at
	// the data first.
	calls := res.ToolCalls()
	for i := len(calls) - 1; i >= 0; i-- {
		if tc := calls[i]; tc.Query != "" {
			r.Query = tc.Query
			r.Dialect = firstSet(a.s.dialect, tc.Dialect, foundry.Dialect(tc.Query))
			break
		}
	}
	return r, nil
}

// FoundryFailingFix is the fix when Foundry answers with a server error.
const FoundryFailingFix = "Foundry is failing right now. Try again in a few minutes."

func foundryDoctor(ctx context.Context, a *foundryAgent, cred *entra.Credential) []Check {
	var out []Check
	add := func(c Check) { out = append(out, c) }
	if _, err := a.c.Tokens.Token(ctx, entra.ScopeFoundry); err != nil {
		c := Check{Name: "Signed in to Microsoft Entra ID", Code: "auth", Detail: ErrText(err)}
		if cred != nil {
			c.Fix = signInFix(cred.Method())
			if cred.Method() == "user" && entra.AppBlocked(err) && cred.ClientID() == entra.DefaultClientID {
				c.Why = "Your tenant doesn't allow the Countermark app to sign in to Foundry yet: an admin has to consent to it, or it's blocked."
				c.Fix = "Ask an admin to consent to Countermark, or sign in through the Azure CLI: auth.method azure-cli"
			}
		}
		if !signInNetCheck(&c, err) {
			signInProblem(&c, err)
		}
		return append(out, c)
	}
	if cred != nil {
		add(Check{Name: "Signed in to Microsoft Entra ID", OK: true, Detail: signedInDetail(cred)})
	} else {
		add(Check{Name: "Signed in to Microsoft Entra ID", OK: true})
	}
	t := a.s.target
	roleFix := "Ask for the Foundry User role (it was called Azure AI User) on the project."
	if t.Route == foundry.RouteApplication {
		add(Check{Name: "Agent application", OK: true, Detail: t.Application + ", stateless: each question stands alone",
			Note: "Calling an application needs the Foundry User role on the application itself."})
	} else {
		ag, err := a.c.GetAgent(ctx, t.Agent)
		switch {
		case err != nil && foundry.IsStatus(err, http.StatusNotFound):
			add(Check{Name: "Agent found", Code: "config", Detail: ErrText(err), Fix: "Check agent.name against the agents in the Foundry project."})
			return out
		case err != nil && foundry.IsStatus(err, http.StatusUnauthorized):
			add(Check{Name: "Agent found", Code: "auth", Detail: ErrText(err), Fix: "Sign in again, as someone with access to the project."})
			return out
		case err != nil && foundry.IsStatus(err, http.StatusForbidden):
			add(Check{Name: "Agent found", Warn: true, Detail: "can't read the agent: " + ErrText(err),
				Why: "Reading an agent needs more than asking it. The question below shows whether asking works.", Fix: roleFix})
		case err != nil && foundry.IsStatus(err, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout):
			add(Check{Name: "Agent found", Code: "unreachable", Detail: ErrText(err), Fix: FoundryFailingFix})
			return out
		case err != nil:
			c := Check{Name: "Agent found", Code: "unreachable", Detail: ErrText(err), Fix: "Check agent.endpoint: copy it from the Foundry portal."}
			problemCheck(&c, err)
			add(c)
			return out
		default:
			out = append(out, foundryAgentChecks(ctx, a, ag)...)
		}
	}
	c := askCheck(ctx, a, "Agent answers")
	if !c.OK && c.Code == "unreachable" && strings.Contains(c.Detail, "HTTP 403") {
		c.Code, c.Fix = "permission", roleFix
	}
	if !c.OK && c.Code == "unreachable" && strings.Contains(c.Detail, "HTTP 401") {
		c.Code, c.Fix = "auth", "Sign in again, as someone with access to the project."
	}
	if !c.OK && c.Code == "unreachable" && c.Fix == "" && strings.Contains(c.Detail, "Foundry answered HTTP 5") {
		c.Fix = FoundryFailingFix
	}
	for i := range out {
		if out[i].Note == fabricToolGone {
			out[i].Note = FabricToolFailing
			if c.OK {
				out[i].Note = FabricToolWorks
			}
		}
	}
	out = append(out, c)
	if a.c.KeepsAnswers() {
		out = append(out, Check{Name: "Test answers kept", Warn: true, Detail: KeptAnswersNote,
			Why: "Foundry turned down store: false for this agent, so it keeps answers as it does by default.",
			Fix: "If that matters, ask the project owner to delete them after a run, or tell us what Foundry said in the --debug log."})
	}
	return out
}

func foundryAgentChecks(ctx context.Context, a *foundryAgent, ag *foundry.Agent) []Check {
	var out []Check
	t := a.s.target
	v := ag.Versions.Latest
	kind := firstSet(v.Definition.Kind, "unknown")
	d := fmt.Sprintf("%s, %s agent, latest version %s", ag.Name, kind, v.Version)
	if tools := v.Definition.ToolTypes(); len(tools) > 0 {
		d += ", tools: " + strings.Join(tools, ", ")
	}
	found := Check{Name: "Agent found", OK: true, Detail: d}
	for _, tt := range v.Definition.ToolTypes() {
		if tt == FabricTool {
			found.Note = fabricToolGone
		}
	}
	out = append(out, found)
	switch kind {
	case "prompt", "hosted":
	case "workflow":
		out = append(out, Check{Name: "Agent kind", Warn: true,
			Detail: "workflow agents were retired on December 1, 2026. Microsoft keeps running workflows only when they're deployed as hosted agents",
			Fix:    "Deploy the workflow's YAML as a hosted agent, and test that."})
	default:
		out = append(out, Check{Name: "Agent kind", Warn: true, Detail: kind + " agents haven't been tried with Countermark; it asks them like prompt agents"})
	}
	if a.s.invocations && kind != "hosted" {
		out = append(out, Check{Name: "Protocol", Code: "config", Detail: "invocations is for hosted agents, and this is a " + kind + " agent", Fix: "Remove protocol: invocations."})
	}
	if t.Version != "" {
		switch kind {
		case "hosted":
			out = append(out, Check{Name: "Version " + t.Version, Warn: true,
				Detail: "a hosted agent's endpoint serves one version at a time, so agent.version isn't used", Fix: "Remove agent.version, or point the endpoint at that version in Foundry."})
		default:
			pv, err := a.c.GetVersion(ctx, t.Agent, t.Version)
			if err != nil {
				out = append(out, Check{Name: "Version " + t.Version, Code: "config", Detail: ErrText(err), Fix: "Check agent.version against the agent's versions in Foundry."})
			} else {
				out = append(out, Check{Name: "Version " + t.Version, OK: true, Detail: firstSet(pv.Status, "found")})
				v = *pv
			}
		}
	}
	if m := v.Definition.Model; m != "" {
		dep, err := a.c.GetDeployment(ctx, m)
		switch {
		case err == nil:
			d := strings.TrimSpace(dep.ModelName + " " + dep.ModelVersion)
			if dep.Sku.Name != "" {
				d += fmt.Sprintf(", %s, capacity %d", dep.Sku.Name, dep.Sku.Capacity)
			}
			out = append(out, Check{Name: "Model deployment " + m, OK: true, Detail: d,
				Note: "Questions count against this deployment's rate limits. If you see 429s, lower run.concurrency."})
		case foundry.IsStatus(err, http.StatusNotFound):
			out = append(out, Check{Name: "Model deployment " + m, Code: "config", Detail: ErrText(err), Fix: "The agent's model deployment is missing. Deploy the model again, or point the agent at another deployment."})
		default:
			out = append(out, Check{Name: "Model deployment " + m, Warn: true, Detail: "can't check: " + ErrText(err)})
		}
	}
	return out
}
