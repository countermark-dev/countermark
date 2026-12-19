package cli

import (
	"context"
	"fmt"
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
		return platform.Check{Name: "What discovery can read", OK: true, Warn: true,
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
