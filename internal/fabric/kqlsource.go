// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"

	"github.com/countermark-dev/countermark/internal/engines/kql"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/sources"
)

// A data agent's KQL database source (type kusto in its definition) is a
// Fabric KQL database. Its query URI comes from Items - Get KQL Database,
// and it's read with the same KQL engine as engine: kql: table mode, with
// every query checked by readonly.CheckKQL and sent with Kusto's read-only
// request properties.

// KQLConn is a KQL database opened by Session.OpenKQL.
type KQLConn struct {
	// Engine runs the KQL. Its Tables lists the tables for table mode.
	Engine *kql.Engine
	// Scope is the token scope its queries ask for, for doctor.
	Scope string
	// Where says where it is, for doctor: the query URI and database.
	Where string
}

// kqlOn starts a KQL query the Router sends to a KQL database, naming it.
// KQL reads // as a comment, as DAX and T-SQL read --.
const kqlOn = "// on: "

type kqlState struct {
	ws, id, name string
	tokens       entra.Tokens
	// Set once connected, under Session.mu.
	conn *KQLConn
	cat  *model.Catalog
	// mu keeps two connects from running at once.
	mu sync.Mutex
}

func (s *Session) kqlSource(ws, id, name string) model.TruthSource {
	st := &kqlState{ws: ws, id: id, name: name, tokens: s.sourceTokens(name)}
	s.kqls[id] = st
	return &sources.Tables{KindName: "kql-tables", Label: "table:" + name, Max: s.S.TableMax,
		Read: func(ctx context.Context) (*model.Catalog, error) {
			conn, err := s.connectKQL(ctx, st)
			if err != nil {
				return nil, err
			}
			cat, err := conn.Engine.TableCatalog(ctx, name)
			if err != nil {
				return nil, err
			}
			s.mu.Lock()
			st.cat = cat
			s.mu.Unlock()
			return cat, nil
		}}
}

// connectKQL finds the KQL database's query URI and opens it.
func (s *Session) connectKQL(ctx context.Context, st *kqlState) (*KQLConn, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s.mu.Lock()
	conn := st.conn
	s.mu.Unlock()
	if conn != nil {
		return conn, nil
	}
	if s.OpenKQL == nil {
		return nil, errors.New("this build of Countermark can't read the KQL database " + st.name)
	}
	db, err := s.C.KQLDatabase(ctx, st.ws, st.id)
	if err != nil {
		return nil, err
	}
	conn, err = s.OpenKQL(db.QueryURI, db.Database, st.tokens)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	st.conn = conn
	s.mu.Unlock()
	return conn, nil
}

// KQLCheck is the doctor result for one KQL database.
type KQLCheck struct {
	Name string
	// Err is set when the database couldn't be found or opened.
	Err error
	// Scope is the token scope its queries ask for, and SignInErr the
	// reason no token could be had for it.
	Scope     string
	SignInErr error
	Where     string
	// Tables is the table count, or TablesErr why they couldn't be read.
	Tables    int
	TablesErr error
}

// CheckKQL opens each KQL database in use, gets a token for it and lists
// its tables, for doctor. The results are in name order.
func (s *Session) CheckKQL(ctx context.Context) []KQLCheck {
	s.mu.Lock()
	var sts []*kqlState
	for _, st := range s.kqls {
		sts = append(sts, st)
	}
	s.mu.Unlock()
	sort.Slice(sts, func(i, j int) bool { return sts[i].name < sts[j].name })
	var out []KQLCheck
	for _, st := range sts {
		c := KQLCheck{Name: st.name}
		conn, err := s.connectKQL(ctx, st)
		if err != nil {
			c.Err = err
			out = append(out, c)
			continue
		}
		c.Scope, c.Where = conn.Scope, conn.Where
		if _, err := st.tokens.Token(ctx, conn.Scope); err != nil {
			c.SignInErr = err
			out = append(out, c)
			continue
		}
		cat, err := conn.Engine.TableCatalog(ctx, st.name)
		if err != nil {
			c.TablesErr = err
		} else {
			c.Tables = len(cat.Tables)
		}
		out = append(out, c)
	}
	return out
}

// kqlEngines lists the KQL databases in use. eng is nil for one not
// connected yet.
func (r *Router) kqlEngines() []named[*kql.Engine] {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	var out []named[*kql.Engine]
	for _, st := range r.s.kqls {
		var eng *kql.Engine
		if st.conn != nil {
			eng = st.conn.Engine
		}
		out = append(out, named[*kql.Engine]{name: st.name, eng: eng, cat: st.cat})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// kqlFor finds the KQL database that has a table.
func (r *Router) kqlFor(table string) (named[*kql.Engine], bool) {
	for _, e := range r.kqlEngines() {
		if e.cat == nil || e.eng == nil {
			continue
		}
		for _, t := range e.cat.Tables {
			if strings.EqualFold(t.Name, table) {
				return e, true
			}
		}
	}
	return named[*kql.Engine]{}, false
}

// pickKQL finds the KQL database a query names, or the only one, and
// connects to it if it isn't yet, as when run works out an answer again.
func (r *Router) pickKQL(ctx context.Context, name string) (model.QueryEngine, error) {
	all := r.kqlEngines()
	for _, e := range all {
		if name == "" && len(all) == 1 || strings.EqualFold(e.name, name) {
			if e.eng != nil {
				return e.eng, nil
			}
			r.s.mu.Lock()
			var st *kqlState
			for _, x := range r.s.kqls {
				if x.name == e.name {
					st = x
				}
			}
			r.s.mu.Unlock()
			if st == nil {
				return nil, errors.New(e.name + " isn't connected yet")
			}
			conn, err := r.s.connectKQL(ctx, st)
			if err != nil {
				return nil, err
			}
			return conn.Engine, nil
		}
	}
	if len(all) == 0 {
		return nil, errors.New("this is a KQL query, and no KQL database is in use")
	}
	return nil, errors.New("this KQL query doesn't say which KQL database it's for. Start it with a line like " + kqlOn + all[0].name)
}
