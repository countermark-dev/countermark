// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/countermark-dev/countermark/internal/platform"
)

// discoveryCheck says what discovery can read with this sign-in, and what
// more access would add. It's never a failure and never asks for access:
// it runs only when every other check passed, and only reads the catalog.
func discoveryCheck(ctx context.Context, conn *platform.Conn, checks []platform.Check) (platform.Check, bool) {
	d := conn.Discovery
	if d == nil || d.Read == nil {
		return platform.Check{}, false
	}
	for _, c := range checks {
		if !c.OK && !c.Warn {
			return platform.Check{}, false
		}
	}
	cat, err := d.Read(ctx, d.Run)
	if err != nil {
		return platform.Check{Name: "What discovery can read", Warn: true,
			Detail: "couldn't read the tables and views: " + strings.TrimSuffix(platform.ErrText(err), "."),
			Fix:    "this doesn't stop a run; measures you write in countermark.yaml still work"}, true
	}
	c := platform.Check{Name: "What discovery can read", OK: true,
		Detail: fmt.Sprintf("%s, %s, %s, %s", count(len(cat.Tables), "table"), count(countDefs(cat, "view"), "view"),
			count(countDefs(cat, "routine"), "routine"), count(countDefs(cat, "history"), "query")+" from history")}
	if len(cat.Denied) > 0 {
		c.Detail += fmt.Sprintf("; %s listed but not readable", count(len(cat.Denied), "table"))
	}
	if len(cat.Unread) > 0 {
		c.Note = "Discovery didn't read: " + strings.Join(cat.Unread, "; ") + ". Countermark never asks for more access."
	}
	return c, true
}

// Schemas of the --json outputs that have no file format of their own.
const (
	DoctorSchema  = "countermark.doctor/1"
	DiffSchema    = "countermark.diff/1"
	VersionSchema = "countermark.version/1"
)

// doctorCheck is one check in doctor --json.
type doctorCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // ok, warn or fail
	Detail  string `json:"detail,omitempty"`
	Why     string `json:"why,omitempty"`
	Fix     string `json:"fix,omitempty"`
	Command string `json:"command,omitempty"`
	Note    string `json:"note,omitempty"`
	Code    string `json:"code,omitempty"` // auth, permission, unreachable or config, on a failure
}

// writeDoctorJSON writes doctor --json: the schema, whether every check
// passed, and the checks.
func writeDoctorJSON(w io.Writer, checks []platform.Check) error {
	out := struct {
		Schema string        `json:"schema"`
		OK     bool          `json:"ok"`
		Checks []doctorCheck `json:"checks"`
	}{Schema: DoctorSchema, OK: true, Checks: []doctorCheck{}}
	for _, c := range checks {
		status := "ok"
		switch {
		case c.OK:
		case c.Warn:
			status = "warn"
		default:
			status, out.OK = "fail", false
		}
		out.Checks = append(out.Checks, doctorCheck{Name: c.Name, Status: status, Detail: c.Detail, Why: c.Why, Fix: c.Fix,
			Command: c.Command, Note: c.Note, Code: c.Code})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
