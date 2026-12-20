// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package report

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"

	"github.com/countermark-dev/countermark/internal/model"
)

var (
	//go:embed assets/report.html.tmpl
	pageTemplate string
	//go:embed assets/report.css
	pageCSS string
	//go:embed assets/report.js
	pageJS string
)

// shownFailures is how many failure cards show before "Show N more".
const shownFailures = 5

var page = template.Must(template.New("report").Funcs(template.FuncMap{
	"sub":         func(a, b int) int { return a - b },
	"deref":       func(b *bool) bool { return b != nil && *b },
	"num":         func(n *int) int { return *n },
	"historyNote": model.HistoryNote,
	"deltaText": func(d int) string {
		switch {
		case d > 0:
			return fmt.Sprintf("▲ %d", d)
		case d < 0:
			return fmt.Sprintf("▼ %d", -d)
		}
		return "no change"
	},
	"deltaClass": func(d int) string {
		switch {
		case d > 0:
			return "c-green"
		case d < 0:
			return "c-red"
		}
		return "lbl"
	},
	"verdictText": func(v string) string {
		switch v {
		case "error":
			return "not answered"
		case "not-run":
			return "not run"
		}
		return v
	},
}).Parse(pageTemplate))

type pageData struct {
	V                      View
	CSS                    template.CSS
	JS                     template.JS
	JSON, Markdown         string
	ScoreStamp             string
	PassW, FailW, UnclearW int
	Shown                  int
}

// WriteHTML writes the self-contained HTML report: no network requests, works offline.
func WriteHTML(w io.Writer, v View) error {
	j, err := json.Marshal(JSONOf(v))
	if err != nil {
		return err
	}
	d := pageData{V: v, CSS: template.CSS(pageCSS), JS: template.JS(pageJS), JSON: string(j), Markdown: MarkdownText(v), Shown: shownFailures}
	switch BadgeColor(v.Score) {
	case "#0B6E4F":
		d.ScoreStamp = "g"
	case "#B54708":
		d.ScoreStamp = "a"
	default:
		d.ScoreStamp = "r"
	}
	if s := v.Scored; s > 0 {
		d.PassW = v.Counts.Pass * 100 / s
		d.FailW = v.Counts.Fail * 100 / s
		d.UnclearW = 100 - d.PassW - d.FailW
		if v.Counts.Unclear == 0 {
			d.UnclearW = 0
		}
	}
	var buf bytes.Buffer
	if err := page.Execute(&buf, d); err != nil {
		return err
	}
	_, err = w.Write(buf.Bytes())
	return err
}
