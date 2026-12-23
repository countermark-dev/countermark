// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/model"
)

// SQL Server and Azure SQL, as a source of right answers.
//
//	engine:
//	  sqlserver:
//	    server: sales.database.windows.net   # host, host:port or host\instance
//	    database: Sales
//	    auth: { method: azure-cli }           # or password, user, service-principal, env
//	    measures:
//	      - { name: revenue, expr: SUM(amount), table: dbo.orders, date_column: order_date }
//
// Every query is one SELECT, checked before it's sent, and runs in a
// transaction that is rolled back.
const kindSQLServer = "sqlserver"

// sqlScope is the Azure SQL resource. The server names it during login as
// https://database.windows.net/, so the scope has two slashes.
const sqlScope = "https://database.windows.net//.default"

// SQLServerEnv lets tests use a fixed token instead of signing in.
var SQLServerEnv = struct{ Tokens entra.Tokens }{}

func init() { engineOpeners[kindSQLServer] = openSQLServer }

func openSQLServer(ctx context.Context, cfg *config.Config) (*Conn, error) {
	server := strings.TrimSpace(cfg.Agent.String("server"))
	database := strings.TrimSpace(cfg.Agent.String("database"))
	if server == "" {
		return nil, &config.Error{What: "engine.sqlserver has no server", Fix: "add server: <host>, like server: sales.database.windows.net"}
	}
	if database == "" {
		return nil, &config.Error{What: "engine.sqlserver has no database", Fix: "add database: <name>"}
	}
	host, port, instance, err := splitServer(server, cfg.Agent.String("port"))
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("database", database)
	q.Set("app name", "countermark")
	switch enc := strings.ToLower(cfg.Agent.String("encrypt")); enc {
	case "", "true":
		q.Set("encrypt", "true")
	case "strict", "false":
		q.Set("encrypt", enc)
	default:
		return nil, &config.Error{What: "engine.sqlserver.encrypt is " + enc, Fix: "use true (the default), strict or false"}
	}
	switch tsc := strings.ToLower(cfg.Agent.String("trust_server_certificate")); tsc {
	case "", "false":
	case "true":
		q.Set("TrustServerCertificate", "true")
	default:
		return nil, &config.Error{What: "engine.sqlserver.trust_server_certificate is " + tsc, Fix: "use true or false"}
	}
	u := &url.URL{Scheme: "sqlserver", Host: host, RawQuery: q.Encode()}
	if port != "" {
		u.Host = net.JoinHostPort(host, port)
	}
	if instance != "" {
		u.Path = instance
	}

	method := cfg.Auth.Method
	var connector *mssql.Connector
	var signIn func(ctx context.Context) Check
	who := ""
	switch method {
	case "password":
		user, err := authSetting(cfg, "user", "username")
		if err != nil {
			return nil, &config.Error{What: "engine.sqlserver." + err.Error(), Fix: "set it before running Countermark"}
		}
		if user == "" {
			return nil, &config.Error{What: "engine.sqlserver.auth has method password but no user", Fix: "add user: <login name>"}
		}
		pass, err := passwordSetting(cfg, kindSQLServer, "SQLSERVER_PASSWORD")
		if err != nil {
			return nil, err
		}
		u.User = url.UserPassword(user, pass)
		mc, err := msdsn.Parse(u.String())
		if err != nil {
			return nil, &config.Error{What: "engine.sqlserver: " + err.Error(), Fix: "check server and database"}
		}
		connector = mssql.NewConnectorConfig(mc)
		who = "as " + user
	case "user", "service-principal", "env", "azure-cli", "token":
		tokens := SQLServerEnv.Tokens
		var cred *entra.Credential
		if tokens == nil {
			cred, err = fabricCredential(cfg)
			if err != nil {
				return nil, err
			}
			tokens = cred
		}
		mc, err := msdsn.Parse(u.String())
		if err != nil {
			return nil, &config.Error{What: "engine.sqlserver: " + err.Error(), Fix: "check server and database"}
		}
		connector, err = mssql.NewActiveDirectoryTokenConnector(mc, mssql.FedAuthADALWorkflowPassword,
			func(ctx context.Context, spn, _ string) (string, error) {
				scope := spn
				if !strings.HasSuffix(scope, "/.default") {
					scope += "/.default"
				}
				return tokens.Token(ctx, scope)
			})
		if err != nil {
			return nil, err
		}
		who = "with Microsoft Entra (" + method + ")"
		signIn = func(ctx context.Context) Check {
			c := Check{Name: "Signed in to Microsoft Entra"}
			if _, err := tokens.Token(ctx, sqlScope); err != nil {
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
		return nil, &config.Error{What: fmt.Sprintf("engine.sqlserver.auth.method %q doesn't work with SQL Server", method),
			Fix: "use password (a SQL login), azure-cli, user, service-principal, env or token"}
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	e := &sqlm.Engine{D: sqlm.TSQL, Run: sqlm.DB(db, false)}
	e.Tables = func(ctx context.Context) ([]model.Table, map[string]bool, error) {
		return sqlServerTables(ctx, e)
	}
	return openSQLSource(cfg, &sqlSource{
		name:    kindSQLServer,
		label:   "SQL Server",
		where:   fmt.Sprintf("%s, database %s, %s", server, database, who),
		engine:  e,
		read:    dbread.SQLServer(dbread.Of(e.D)),
		signIn:  signIn,
		explain: explainSQLServer,
		ping:    "SELECT 1 AS v",
		close:   db.Close,
	})
}

// splitServer reads host, host:port, host,port or host\instance.
func splitServer(server, port string) (host, p, instance string, err error) {
	host = strings.TrimPrefix(strings.TrimPrefix(server, "tcp:"), "sqlserver://")
	if i := strings.IndexByte(host, '\\'); i >= 0 {
		host, instance = host[:i], host[i+1:]
	}
	if i := strings.LastIndexAny(host, ",:"); i >= 0 && !strings.Contains(host[:i], ":") {
		host, p = host[:i], host[i+1:]
	}
	if port != "" {
		p = port
	}
	if p != "" {
		if n, e := strconv.Atoi(p); e != nil || n < 1 || n > 65535 {
			return "", "", "", &config.Error{What: "engine.sqlserver port is " + p, Fix: "use a port number, like 1433"}
		}
	}
	if host == "" {
		return "", "", "", &config.Error{What: "engine.sqlserver.server is " + server, Fix: "use a host name, like sales.database.windows.net"}
	}
	return host, p, instance, nil
}

var tsqlNumeric = map[string]bool{"int": true, "bigint": true, "smallint": true, "tinyint": true, "decimal": true,
	"numeric": true, "float": true, "real": true, "money": true, "smallmoney": true}

// sqlServerTables lists the user tables and views and their columns.
func sqlServerTables(ctx context.Context, e *sqlm.Engine) ([]model.Table, map[string]bool, error) {
	t, err := e.Execute(ctx, `SELECT c.TABLE_SCHEMA, c.TABLE_NAME, c.COLUMN_NAME, c.DATA_TYPE
FROM INFORMATION_SCHEMA.COLUMNS c
JOIN INFORMATION_SCHEMA.TABLES t ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME
WHERE c.TABLE_SCHEMA NOT IN ('sys', 'INFORMATION_SCHEMA')
ORDER BY c.TABLE_SCHEMA, c.TABLE_NAME, c.ORDINAL_POSITION`)
	if err != nil {
		return nil, nil, err
	}
	tables, numeric := tablesFromRows(t, "dbo", tsqlNumeric)
	return tables, numeric, nil
}

// tablesFromRows reads schema, table, column, type rows. Tables in the
// default schema are named without it.
func tablesFromRows(t *model.ResultTable, defaultSchema string, numericTypes map[string]bool) ([]model.Table, map[string]bool) {
	var tables []model.Table
	numeric := map[string]bool{}
	idx := map[string]int{}
	for _, r := range t.Rows {
		if len(r) < 4 {
			continue
		}
		schema, table, col, typ := r[0].Text, r[1].Text, r[2].Text, strings.ToLower(r[3].Text)
		name := table
		if !strings.EqualFold(schema, defaultSchema) {
			name = schema + "." + table
		}
		i, ok := idx[name]
		if !ok {
			i = len(tables)
			idx[name] = i
			tables = append(tables, model.Table{Name: name})
		}
		key := keyish(col)
		if numericTypes[typ] {
			numeric[name+"["+col+"]"] = true
		}
		tables[i].Columns = append(tables[i].Columns, model.Column{Name: col, Numeric: numericTypes[typ] && !key, Key: key})
	}
	return tables, numeric
}

func keyish(n string) bool {
	l := strings.ToLower(n)
	return strings.HasSuffix(l, "key") || strings.HasSuffix(l, " id") || strings.HasSuffix(l, "_id") || l == "id" ||
		(strings.HasSuffix(n, "ID") && len(n) > 2)
}

// sqlServerErrors explain SQL Server's error numbers in doctor. Each check
// gives the Code, Why and Fix of a failed check whose error has one of nums.
var sqlServerErrors = []struct {
	nums []int32
	c    Check
}{
	{[]int32{18456}, Check{Name: "Connected to SQL Server", Code: "auth",
		Why: "SQL Server turned away the login.",
		Fix: "Check auth.user and the password variable, or the Entra account. With Entra, the account needs a user in the database: CREATE USER [name] FROM EXTERNAL PROVIDER."}},
	{[]int32{4060}, Check{Name: "Connected to SQL Server", Code: "permission",
		Why: "The login can't open the database.",
		Fix: "Check engine.sqlserver.database, and give the login a user in that database."}},
	{[]int32{229, 230, 262, 297}, Check{Name: "Measure …", Code: "permission",
		Why: "The login can't read this.",
		Fix: "Give it read access, for example: ALTER ROLE db_datareader ADD MEMBER [name]."}},
	{[]int32{208}, Check{Name: "Measure …", Code: "config",
		Why: "The table or view doesn't exist, or the login can't see it.",
		Fix: "Check the table name, with its schema, like dbo.orders."}},
	{[]int32{207}, Check{Name: "Measure …", Code: "config",
		Why: "A column doesn't exist.",
		Fix: "Check date_column and dimensions against the table's columns."}},
	{[]int32{40613, 40197, 40501}, Check{Name: "Connected to SQL Server", Code: "unreachable",
		Why: "The database isn't available right now. A serverless Azure SQL database may be waking up.",
		Fix: "Wait a minute and run doctor again."}},
}

var sqlServerUnreachable = Check{Name: "Connected to SQL Server", Code: "unreachable",
	Why: "Countermark couldn't reach the server.",
	Fix: "Check engine.sqlserver.server and the port. For Azure SQL, add your IP address to the server's firewall rules."}

var sqlServerCert = Check{Name: "Connected to SQL Server", Code: "config",
	Why: "The server's TLS certificate isn't trusted.",
	Fix: "Use the server's full name. For a local server with its own certificate, set trust_server_certificate: true."}

// explainSQLServer fills in a failed check from SQL Server's error number.
func explainSQLServer(c *Check, err error) {
	from := func(e Check) { c.Code, c.Why, c.Fix = e.Code, e.Why, e.Fix }
	var me mssql.Error
	var pe *mssql.Error
	if errors.As(err, &pe) || errors.As(err, &me) {
		if pe != nil {
			me = *pe
		}
		for _, x := range sqlServerErrors {
			for _, n := range x.nums {
				if n == me.Number {
					from(x.c)
					return
				}
			}
		}
		return
	}
	var ne net.Error
	if errors.As(err, &ne) || strings.Contains(err.Error(), "unable to open tcp connection") || strings.Contains(err.Error(), "no such host") {
		from(sqlServerUnreachable)
		return
	}
	if strings.Contains(err.Error(), "certificate") {
		from(sqlServerCert)
	}
}
