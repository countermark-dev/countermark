// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/model"
)

// PostgreSQL, as a source of right answers.
//
//	engine:
//	  postgres:
//	    host: sales.postgres.database.azure.com
//	    database: sales
//	    auth: { method: password, user: countermark_reader, password: ${PGPASSWORD} }
//	    measures:
//	      - { name: revenue, expr: SUM(amount), table: public.orders, date_column: order_date }
//
// Every query is one SELECT, checked before it's sent, and runs in a
// read-only transaction that is rolled back. The session is read-only too.
const kindPostgres = "postgres"

// pgScope is Azure Database for PostgreSQL, for Microsoft Entra sign-in.
const pgScope = "https://ossrdbms-aad.database.windows.net/.default"

// PostgresEnv lets tests use a fixed token instead of signing in.
var PostgresEnv = struct{ Tokens entra.Tokens }{}

func init() { engineOpeners[kindPostgres] = openPostgres }

var pgSSLModes = map[string]bool{"disable": true, "allow": true, "prefer": true, "require": true, "verify-ca": true, "verify-full": true}

func openPostgres(ctx context.Context, cfg *config.Config) (*Conn, error) {
	host := strings.TrimSpace(cfg.Agent.String("host"))
	database := strings.TrimSpace(cfg.Agent.String("database"))
	if host == "" {
		return nil, &config.Error{What: "engine.postgres has no host", Fix: "add host: <name>, like host: sales.postgres.database.azure.com"}
	}
	if database == "" {
		return nil, &config.Error{What: "engine.postgres has no database", Fix: "add database: <name>"}
	}
	port := strings.TrimSpace(cfg.Agent.String("port"))
	if port == "" {
		port = "5432"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return nil, &config.Error{What: "engine.postgres.port is " + port, Fix: "use a port number, like 5432"}
	}
	ssl := strings.ToLower(strings.TrimSpace(cfg.Agent.String("sslmode")))
	if ssl == "" {
		ssl = "prefer"
	}
	if !pgSSLModes[ssl] {
		return nil, &config.Error{What: "engine.postgres.sslmode is " + ssl, Fix: "use disable, allow, prefer (the default), require, verify-ca or verify-full"}
	}

	method := cfg.Auth.Method
	user, err := authSetting(cfg, "user", "username")
	if err != nil {
		return nil, &config.Error{What: "engine.postgres." + err.Error(), Fix: "set it before running Countermark"}
	}
	if user == "" {
		return nil, &config.Error{What: "engine.postgres.auth has no user", Fix: "add user: <role name>. With Microsoft Entra, it's the Entra user or group name"}
	}
	q := url.Values{}
	q.Set("sslmode", ssl)
	q.Set("application_name", "countermark")
	q.Set("default_transaction_read_only", "on")
	u := &url.URL{Scheme: "postgres", User: url.User(user), Host: net.JoinHostPort(host, port), Path: "/" + database, RawQuery: q.Encode()}
	pc, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, &config.Error{What: "engine.postgres: " + err.Error(), Fix: "check host, port, database and sslmode"}
	}

	var opts []stdlib.OptionOpenDB
	var signIn func(ctx context.Context) Check
	who := "as " + user
	switch method {
	case "password":
		pass, err := passwordSetting(cfg, kindPostgres, "PGPASSWORD")
		if err != nil {
			return nil, err
		}
		pc.Password = pass
	// Not user: browser sign-in goes through the Countermark app, which has
	// no permission for Azure Database for PostgreSQL. The Azure CLI and a
	// service principal bring their own app.
	case "service-principal", "env", "azure-cli":
		tokens := PostgresEnv.Tokens
		var cred *entra.Credential
		if tokens == nil {
			cred, err = fabricCredential(cfg)
			if err != nil {
				return nil, err
			}
			tokens = cred
		}
		opts = append(opts, stdlib.OptionBeforeConnect(func(ctx context.Context, c *pgx.ConnConfig) error {
			tok, err := tokens.Token(ctx, pgScope)
			if err != nil {
				return err
			}
			c.Password = tok
			return nil
		}))
		who = "as " + user + ", with Microsoft Entra (" + method + ")"
		signIn = func(ctx context.Context) Check {
			c := Check{Name: "Signed in to Microsoft Entra"}
			if _, err := tokens.Token(ctx, pgScope); err != nil {
				c.Code, c.Detail = "auth", ErrText(err)
				if !signInProblem(&c, err) {
					c.Fix = signInFix(method)
				}
				return c
			}
			c.OK = true
			c.Detail = method
			if cred != nil {
				c.Detail = signedInDetail(cred)
			}
			return c
		}
	default:
		return nil, &config.Error{What: fmt.Sprintf("engine.postgres.auth.method %q doesn't work with Postgres", method),
			Fix: "use password, or for Azure Database for PostgreSQL azure-cli, service-principal or env"}
	}
	pc.ConnectTimeout = 30 * time.Second
	db := stdlib.OpenDB(*pc, opts...)
	db.SetMaxOpenConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	e := &sqlm.Engine{D: sqlm.Postgres, Run: sqlm.DB(db, true)}
	e.Tables = func(ctx context.Context) ([]model.Table, map[string]bool, error) { return postgresTables(ctx, e) }
	return openSQLSource(cfg, &sqlSource{
		name:    kindPostgres,
		label:   "Postgres",
		where:   fmt.Sprintf("%s, database %s, %s", host, database, who),
		engine:  e,
		read:    dbread.Postgres(dbread.Of(e.D)),
		signIn:  signIn,
		explain: explainPostgres,
		ping:    "SELECT 1 AS v",
		close:   db.Close,
	})
}

var pgNumeric = map[string]bool{"smallint": true, "integer": true, "bigint": true, "numeric": true, "decimal": true,
	"real": true, "double precision": true, "money": true}

// postgresTables lists the tables and views the role can see, and their columns.
func postgresTables(ctx context.Context, e *sqlm.Engine) ([]model.Table, map[string]bool, error) {
	t, err := e.Execute(ctx, `SELECT c.table_schema, c.table_name, c.column_name, c.data_type
FROM information_schema.columns c
JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name
WHERE c.table_schema NOT IN ('pg_catalog', 'information_schema') AND c.table_schema NOT LIKE 'pg_toast%'
ORDER BY c.table_schema, c.table_name, c.ordinal_position`)
	if err != nil {
		return nil, nil, err
	}
	tables, numeric := tablesFromRows(t, "public", pgNumeric)
	return tables, numeric, nil
}

// postgresErrors explain Postgres error codes in doctor.
var postgresErrors = []struct {
	codes []string
	c     Check
}{
	{[]string{"28P01", "28000"}, Check{Name: "Connected to Postgres", Code: "auth",
		Why: "Postgres turned away the sign-in.",
		Fix: "Check auth.user and the password variable. With Microsoft Entra, the user must be an Entra role on the server: SELECT * FROM pgaadauth_create_principal('name', false, false)."}},
	{[]string{"3D000"}, Check{Name: "Connected to Postgres", Code: "config",
		Why: "The database doesn't exist.",
		Fix: "Check engine.postgres.database."}},
	{[]string{"42501"}, Check{Name: "Measure …", Code: "permission",
		Why: "The role can't read this.",
		Fix: "Give it read access, for example: GRANT pg_read_all_data TO name, or GRANT SELECT ON the table."}},
	{[]string{"42P01"}, Check{Name: "Measure …", Code: "config",
		Why: "The table or view doesn't exist, or the role can't see it.",
		Fix: "Check the table name, with its schema when it isn't public, like sales.orders."}},
	{[]string{"42703"}, Check{Name: "Measure …", Code: "config",
		Why: "A column doesn't exist.",
		Fix: "Check date_column and dimensions against the table's columns."}},
}

var postgresUnreachable = Check{Name: "Connected to Postgres", Code: "unreachable",
	Why: "Countermark couldn't reach the server.",
	Fix: "Check engine.postgres.host and the port. For Azure Database for PostgreSQL, add your IP address to the server's firewall rules."}

var postgresTLS = Check{Name: "Connected to Postgres", Code: "config",
	Why: "The server needs an encrypted connection, or its certificate isn't trusted.",
	Fix: "Set engine.postgres.sslmode to require. Use verify-full only when this machine trusts the server's certificate."}

// explainPostgres fills in a failed check from the Postgres error code.
func explainPostgres(c *Check, err error) {
	from := func(e Check) { c.Code, c.Why, c.Fix = e.Code, e.Why, e.Fix }
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		for _, x := range postgresErrors {
			for _, code := range x.codes {
				if code == pe.Code {
					from(x.c)
					return
				}
			}
		}
		return
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "tls") || strings.Contains(msg, "certificate") || strings.Contains(msg, "ssl"):
		from(postgresTLS)
	case errors.As(err, new(net.Error)) || strings.Contains(msg, "dial") || strings.Contains(msg, "no such host") || strings.Contains(msg, "connect:"):
		from(postgresUnreachable)
	}
}
