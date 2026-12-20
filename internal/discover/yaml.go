// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package discover

import (
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// YAML writes a proposal as one entry of engine.<name>.measures, in the
// order a person reads it, with a comment saying where it came from.
func (p Proposal) YAML() *yaml.Node {
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	m.HeadComment = "Found by countermark discover. " + EvidenceText(p.Evidence) + "."
	add := func(k string, v *yaml.Node) {
		m.Content = append(m.Content, scalar(k), v)
	}
	add("name", scalar(p.Name))
	add("expr", scalar(p.Expr))
	add("table", scalar(p.Table))
	add("date_column", scalar(p.DateColumn))
	if p.FiscalStart > 1 {
		add("fiscal_start_month", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(p.FiscalStart)})
	}
	if c := p.Calendar; c != nil {
		cm := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Style: yaml.FlowStyle}
		for _, kv := range [][2]string{{"table", c.Table}, {"date_column", c.Date}, {"fiscal_year", c.Year}, {"fiscal_period", c.Period},
			{"fiscal_quarter", c.Quarter}, {"fiscal_week", c.Week}} {
			if kv[1] != "" {
				cm.Content = append(cm.Content, scalar(kv[0]), scalar(kv[1]))
			}
		}
		add("calendar", cm)
	}
	if len(p.Dims) > 0 {
		dims := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
		for _, d := range p.Dims {
			dims.Content = append(dims.Content, scalar(d.Name))
		}
		add("dimensions", dims)
	}
	if p.Filter != "" {
		add("filter", scalar(p.Filter))
	}
	if len(p.Joins) > 0 {
		js := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, j := range p.Joins {
			jm := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Style: yaml.FlowStyle}
			on := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
			for _, pair := range j.On {
				on.Content = append(on.Content, &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle,
					Content: []*yaml.Node{scalar(pair[0]), scalar(pair[1])}})
			}
			jm.Content = append(jm.Content, scalar("table"), scalar(j.Table), scalar("on"), on)
			if j.Filter != "" {
				jm.Content = append(jm.Content, scalar("filter"), scalar(j.Filter))
			}
			js.Content = append(js.Content, jm)
		}
		add("joins", js)
	}
	add("grade", scalar(p.Grade))
	if len(p.Evidence) > 0 {
		add("evidence", scalar(EvidenceText(p.Evidence)))
	}
	if len(p.Alternatives) > 0 {
		as := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, a := range p.Alternatives {
			am := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			am.Content = append(am.Content, scalar("label"), scalar(a.Label))
			if a.Expr != "" && a.Expr != p.Expr {
				am.Content = append(am.Content, scalar("expr"), scalar(a.Expr))
			}
			am.Content = append(am.Content, scalar("filter"), scalar(a.Filter))
			if a.DateColumn != "" && a.DateColumn != p.DateColumn {
				am.Content = append(am.Content, scalar("date_column"), scalar(a.DateColumn))
			}
			as.Content = append(as.Content, am)
		}
		add("alternatives", as)
	}
	return m
}

func scalar(s string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
	if s == "" || strings.ContainsAny(s, ":#'\"{}[],&*!|>%@`") || strings.TrimSpace(s) != s {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}
