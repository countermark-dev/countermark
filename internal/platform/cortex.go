// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/httplog"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/snowflake"
	"github.com/countermark-dev/countermark/internal/sources/file"
)

func init() { Register(config.KindCortex, "Snowflake Cortex Analyst", openCortex) }

// CortexEnv replaces parts of the Snowflake connection in tests.
var CortexEnv = struct {
	Tokens snowflake.Tokens
	HTTP   *http.Client
	Sleep  func(ctx context.Context, d time.Duration) error
}{}

// CortexCostNote is what doctor and run say about Cortex Analyst billing.
// The Snowflake docs (read 2026-12-09) say Analyst is billed by the number
// of messages, that only successful (HTTP 200) answers count, and that
// running the SQL Analyst writes costs warehouse time on top.
const CortexCostNote = "Each test is one Cortex Analyst message, and Snowflake bills Analyst by message (only successful ones count). " +
	"Running the SQL each answer comes with also uses your warehouse."

func cortexSettings(cfg *config.Config) (snowflake.Settings, []model.TruthSource, error) {
	name := cfg.Agent.Name
	for _, k := range []string{"semantic_view", "semantic_model_file"} {
		if name == "" {
			name = cfg.Agent.String(k)
		}
	}
	s := snowflake.Settings{Target: snowflake.ParseTarget(name), ModelFile: cfg.Agent.String("model_file")}
	if v := cfg.Agent.String("fiscal_start_month"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 12 {
			return s, nil, &config.Error{What: fmt.Sprintf("agent.fiscal_start_month is %s", v), Fix: "use a month number from 1 to 12"}
		}
		s.FiscalStart = n
	}
	files, err := cortexSources(cfg, &s, "a Cortex Analyst agent")
	if err != nil {
		return s, nil, err
	}
	if cfg.Agent.DataOnly {
		if s.Auto {
			return s, nil, &config.Error{What: "auto reads Cortex Analyst's semantic view, and this agent isn't Cortex Analyst",
				Fix: "name the sources: - semantic_view: DB.SCHEMA.VIEW or - tables: DB.SCHEMA"}
		}
		return s, files, nil
	}
	if name == "" {
		return s, nil, &config.Error{What: "agent.name is missing", Fix: "set it to the semantic view Cortex Analyst answers from, like SALES.PUBLIC.ORDERS_SV, or a model file on a stage, like @SALES.PUBLIC.MODELS/orders.yaml"}
	}
	return s, files, nil
}

// cortexAccount is the account from agent.workspace, agent.account or
// SNOWFLAKE_ACCOUNT.
func cortexAccount(cfg *config.Config) string {
	for _, v := range []string{cfg.Agent.Workspace, cfg.Agent.String("account"), os.Getenv("SNOWFLAKE_ACCOUNT")} {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstSet(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// cortexTokens picks the sign-in from auth.method.
func cortexTokens(cfg *config.Config, jwtAccount string) (snowflake.Tokens, error) {
	get := func(keys ...string) string {
		v, _ := authSetting(cfg, keys...)
		return v
	}
	keyPair := func(user, key, pass string) (snowflake.Tokens, error) {
		if user == "" || key == "" {
			return nil, &config.Error{What: "key-pair sign-in needs user and private_key",
				Fix: "set auth.user to the Snowflake user, and auth.private_key to the key file's path: private_key: ${SNOWFLAKE_PRIVATE_KEY_PATH}"}
		}
		k, err := snowflake.LoadKey(key, pass)
		if err != nil {
			return nil, &config.Error{What: err.Error(), Fix: "check auth.private_key and auth.private_key_passphrase"}
		}
		if a := get("account"); a != "" {
			_, jwtAccount = snowflake.Account(a)
		}
		return &snowflake.KeyPair{Account: jwtAccount, User: user, Key: k}, nil
	}
	switch cfg.Auth.Method {
	case "keypair":
		return keyPair(get("user", "username"), get("private_key", "private_key_path", "private_key_file"), get("private_key_passphrase", "passphrase"))
	case "token":
		t := get("token")
		if t == "" {
			return nil, &config.Error{What: "auth.token is missing", Fix: "set it from an environment variable: token: ${SNOWFLAKE_TOKEN}"}
		}
		return snowflake.StaticToken{Value: t, Kind: snowflake.TypePAT}, nil
	case "oauth":
		t := get("token")
		if t == "" {
			return nil, &config.Error{What: "auth.token is missing", Fix: "set it to an OAuth access token from an environment variable: token: ${SNOWFLAKE_OAUTH_TOKEN}"}
		}
		return snowflake.StaticToken{Value: t, Kind: snowflake.TypeOAuth}, nil
	case "env":
		if t := os.Getenv("SNOWFLAKE_TOKEN"); t != "" {
			return snowflake.StaticToken{Value: t, Kind: snowflake.TypePAT}, nil
		}
		if key := firstSet(os.Getenv("SNOWFLAKE_PRIVATE_KEY"), os.Getenv("SNOWFLAKE_PRIVATE_KEY_PATH")); key != "" {
			return keyPair(os.Getenv("SNOWFLAKE_USER"), key, os.Getenv("SNOWFLAKE_PRIVATE_KEY_PASSPHRASE"))
		}
		return nil, &config.Error{What: "auth.method env found no Snowflake credentials",
			Fix: "set SNOWFLAKE_TOKEN to a programmatic access token, or SNOWFLAKE_USER and SNOWFLAKE_PRIVATE_KEY_PATH"}
	case "user", "":
		return nil, &config.Error{What: "Snowflake needs key-pair, token or OAuth sign-in here",
			Fix: "set auth.method keypair with user and private_key, or auth.method token with token: ${SNOWFLAKE_TOKEN}"}
	}
	return nil, &config.Error{What: fmt.Sprintf("auth.method %s doesn't work with Snowflake", cfg.Auth.Method),
		Fix: "use keypair, token, oauth or env"}
}

func openCortex(ctx context.Context, cfg *config.Config) (*Conn, error) {
	settings, files, err := cortexSettings(cfg)
	if err != nil {
		return nil, err
	}
	c, tokens, err := cortexClient(cfg)
	if err != nil {
		return nil, err
	}
	s := &snowflake.Session{C: c, S: settings}
	return &Conn{
		Label:      "Snowflake Cortex Analyst",
		Engine:     s.Engine(),
		ComputedBy: "Snowflake SQL on warehouse " + firstSet(c.Warehouse, "(the user's default)"),
		AskNote:    CortexCostNote,
		LoadSources: func(ctx context.Context) ([]model.TruthSource, error) {
			srcs, err := s.Build(ctx)
			if err != nil {
				var nt *snowflake.NothingToTest
				if errors.As(err, &nt) && len(files) > 0 {
					return files, nil
				}
				return nil, err
			}
			return append(srcs, files...), nil
		},
		Agent: func(ctx context.Context, _ []model.Test) (model.AgentClient, error) {
			if _, err := s.Build(ctx); err != nil {
				var nt *snowflake.NothingToTest
				if !errors.As(err, &nt) {
					return nil, err
				}
			}
			return s.Agent(), nil
		},
		Explain: s.Explain,
		Doctor: func(ctx context.Context) []Check {
			var checks func(context.Context, string, func(Check)) bool
			if !cfg.Agent.DataOnly {
				checks = func(ctx context.Context, role string, add func(Check)) bool { return analystChecks(ctx, s, role, add) }
			}
			return cortexDoctor(ctx, s, cfg.Auth.Method, tokens, checks)
		},
	}, nil
}

// cortexDoctor checks sign-in, the warehouse and the sources. agentChecks,
// when set, checks the agent itself after the warehouse, given the role in
// use; returning false stops there.
func cortexDoctor(ctx context.Context, s *snowflake.Session, method string, tokens snowflake.Tokens,
	agentChecks func(ctx context.Context, role string, add func(Check)) bool) []Check {
	var out []Check
	add := func(c Check) { out = append(out, c) }
	if _, _, err := tokens.Token(ctx); err != nil {
		c := Check{Name: "Signed in to Snowflake", Code: "auth", Detail: ErrText(err), Fix: cortexSignInFix(method)}
		if problemCheck(&c, err) {
			c.Name = "Snowflake account answers"
		}
		add(c)
		return out
	}
	t, err := s.C.Execute(ctx, "SELECT CURRENT_USER() AS u, CURRENT_ROLE() AS r, CURRENT_WAREHOUSE() AS w")
	if err != nil {
		// Only a refused token is a sign-in problem. Anything else means the
		// account didn't answer as it should, or the role can't run SQL.
		c := cortexAPICheck("Snowflake account answers", err, "The role can't run statements. Check agent.role and agent.warehouse.")
		switch {
		case snowflake.Unauthenticated(err):
			c.Name, c.Fix = "Signed in to Snowflake", cortexSignInFix(method)
		case c.Code == "permission":
			c.Name = "Signed in to Snowflake"
		case c.Fix == "":
			c.Fix = snowflake.AccountFix
		}
		add(c)
		return out
	}
	cell := func(i int) string {
		if len(t.Rows) == 1 && i < len(t.Rows[0]) {
			return t.Rows[0][i].Text
		}
		return ""
	}
	add(Check{Name: "Signed in to Snowflake", OK: true, Detail: fmt.Sprintf("as %s, role %s (auth.method %s)", cell(0), firstSet(cell(1), "none"), method)})
	if cell(2) == "" {
		add(Check{Name: "Warehouse", Code: "config", Detail: "no warehouse: the user has no default one",
			Fix: "Set agent.warehouse to a warehouse your role can use."})
		return out
	}
	add(Check{Name: "Warehouse", OK: true, Detail: cell(2)})

	if agentChecks != nil && !agentChecks(ctx, firstSet(cell(1), "<role>"), add) {
		return out
	}

	if f := s.S.Target.File; f != "" {
		if _, err := s.C.Execute(ctx, "LIST "+f); err != nil {
			add(cortexAPICheck("Semantic model file", err, "You need READ on the stage, and SELECT on every table the model names."))
		} else {
			d := f
			if s.S.ModelFile == "" {
				d += ": Countermark can't read it from the stage. Set agent.model_file to your local copy to test its metrics and verified queries"
			}
			add(Check{Name: "Semantic model file", OK: true, Detail: d})
		}
	}
	if _, err := s.Build(ctx); err != nil {
		add(cortexAPICheck("Sources found", err, "You need SELECT on the semantic view, and USAGE on its database and schema."))
		return out
	}
	for _, v := range s.Views() {
		name := "Semantic view " + v.Name
		if strings.HasPrefix(v.Name, "@") {
			name = "Semantic model " + v.Name
		}
		m, info, err := s.ReadView(ctx, v.Name)
		switch {
		case err != nil:
			add(cortexAPICheck(name, err, "You need SELECT on the semantic view, and USAGE on its database and schema."))
		case info.Catalog.Calendar == nil:
			add(Check{Name: name, Warn: true, Detail: fmt.Sprintf("%d metrics, no date dimension, so no questions about them", len(info.Catalog.Measures)),
				Fix: "Add a time dimension to the semantic view."})
		default:
			cal := info.Catalog.Calendar
			d := fmt.Sprintf("%d metrics, %d dimensions, %d verified queries, dates %s to %s", len(info.Catalog.Measures), len(info.Catalog.Dimensions),
				len(m.VerifiedQueries), cal.First.Format("2006-01-02"), cal.Last.Format("2006-01-02"))
			c := Check{Name: name, OK: true, Detail: d}
			if len(info.Skipped) > 0 {
				c.Note = "Not tested, as they can't be split by " + cal.DateColumn + ": " + strings.Join(info.Skipped, ", ")
			}
			add(c)
		}
	}
	return out
}

func cortexSignInFix(method string) string {
	switch method {
	case "keypair":
		return "Check auth.user and auth.private_key, and that the public key is set on the user: ALTER USER <user> SET RSA_PUBLIC_KEY = '...'. DESC USER shows its fingerprint."
	case "token":
		return "Check the token in auth.token: it may have expired (the default is 15 days), or need a network policy. Make one in Snowsight under your user, Programmatic access tokens."
	case "oauth":
		return "The OAuth token may have expired. Get a new one from your identity provider."
	}
	return "Set auth.method keypair or token."
}

func cortexAPICheck(name string, err error, permFix string) Check {
	c := Check{Name: name, Detail: ErrText(err)}
	var ce *config.Error
	var nt *snowflake.NothingToTest
	switch {
	case problemCheck(&c, err):
	case snowflake.Unauthenticated(err):
		c.Code = "auth"
	case snowflake.Denied(err):
		c.Code, c.Fix = "permission", permFix
	case errors.As(err, &ce), errors.As(err, &nt):
		c.Code = "config"
	default:
		c.Code = "unreachable"
	}
	return c
}

// cortexSources reads the sources for Cortex Analyst and Cortex Agents
// into s. what names the agent for messages.
func cortexSources(cfg *config.Config, s *snowflake.Settings, what string) ([]model.TruthSource, error) {
	var files []model.TruthSource
	for _, src := range cfg.Sources {
		switch {
		case src.Auto, src.Kind == "verified_queries", src.Kind == "examples":
			s.Auto = true
		case src.Kind == "file":
			files = append(files, file.New(src.File()))
		case src.Kind == "semantic_view":
			ref := snowflake.ViewRef{Name: fmt.Sprint(src.Value)}
			if src.Value == true || ref.Name == "" {
				return nil, &config.Error{What: "a semantic_view source needs its full name", Fix: "write it like semantic_view: SALES.PUBLIC.ORDERS_SV"}
			}
			if v, ok := src.Settings["fiscal_start_month"]; ok {
				n, err := strconv.Atoi(fmt.Sprint(v))
				if err != nil || n < 1 || n > 12 {
					return nil, &config.Error{What: fmt.Sprintf("fiscal_start_month for %s is %v", ref.Name, v), Fix: "use a month number from 1 to 12"}
				}
				ref.FiscalStart = n
			}
			s.Views = append(s.Views, ref)
		case src.Kind == "tables":
			if src.Value == true {
				return nil, &config.Error{What: "a tables source needs a schema or table name", Fix: "write it like tables: SALES.RAW (every table in it) or SALES.RAW.RETURNS"}
			}
			s.Tables = append(s.Tables, fmt.Sprint(src.Value))
			if v, ok := src.Settings["max"]; ok {
				s.TableMax, _ = strconv.Atoi(fmt.Sprint(v))
			}
		case src.Kind == "model":
			return nil, &config.Error{What: "Cortex Analyst reads semantic views, not models", Fix: "use semantic_view: DB.SCHEMA.VIEW"}
		default:
			return nil, &config.Error{What: fmt.Sprintf("%s can't use a %s source", what, src.Kind), Fix: "use auto, semantic_view:, tables: or file:"}
		}
	}
	return files, nil
}

// cortexClient connects to the Snowflake account in the config.
func cortexClient(cfg *config.Config) (*snowflake.Client, snowflake.Tokens, error) {
	host, jwtAccount := snowflake.Account(cortexAccount(cfg))
	if host == "" {
		what := "agent.account is missing"
		if cfg.Agent.DataOnly {
			what = "engine.snowflake.account is missing"
		}
		return nil, nil, &config.Error{What: what, Fix: "set it to the account identifier, like myorg-myaccount (run SELECT CURRENT_ORGANIZATION_NAME() || '-' || CURRENT_ACCOUNT_NAME() to see it)"}
	}
	tokens := CortexEnv.Tokens
	if tokens == nil {
		var err error
		if tokens, err = cortexTokens(cfg, jwtAccount); err != nil {
			return nil, nil, err
		}
	}
	c := snowflake.NewClient(host, tokens)
	c.Warehouse = firstSet(cfg.Agent.String("warehouse"), os.Getenv("SNOWFLAKE_WAREHOUSE"))
	c.Role = firstSet(cfg.Agent.String("role"), os.Getenv("SNOWFLAKE_ROLE"))
	c.HTTP, c.Sleep = CortexEnv.HTTP, CortexEnv.Sleep
	if c.HTTP == nil && DebugLog != nil {
		c.HTTP = httplog.Client(DebugLog, 5*time.Minute, DebugFull)
	}
	return c, tokens, nil
}

// analystChecks checks that the role may use Cortex Analyst.
func analystChecks(ctx context.Context, s *snowflake.Session, roleName string, add func(Check)) bool {
	role, err := s.C.Execute(ctx, "SELECT IS_DATABASE_ROLE_IN_SESSION('SNOWFLAKE.CORTEX_USER') AS a, IS_DATABASE_ROLE_IN_SESSION('SNOWFLAKE.CORTEX_ANALYST_USER') AS b")
	grant := "Ask an admin to run: GRANT DATABASE ROLE SNOWFLAKE.CORTEX_ANALYST_USER TO ROLE " + roleName
	switch {
	case err != nil:
		add(Check{Name: "Cortex Analyst allowed", Warn: true, Detail: "can't check: " + ErrText(err), Note: CortexCostNote})
	case len(role.Rows) == 1 && len(role.Rows[0]) == 2 && (role.Rows[0][0].Text == "true" || role.Rows[0][1].Text == "true"):
		add(Check{Name: "Cortex Analyst allowed", OK: true, Detail: "the role has a Cortex database role", Note: CortexCostNote})
	default:
		add(Check{Name: "Cortex Analyst allowed", Code: "permission", Detail: "the role has neither SNOWFLAKE.CORTEX_USER nor SNOWFLAKE.CORTEX_ANALYST_USER",
			Why: "Cortex Analyst answers only roles with one of them.", Fix: grant})
	}
	return true
}
