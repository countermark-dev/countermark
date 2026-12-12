package fabric_test

import (
	"context"
	"errors"
	"testing"

	"github.com/countermark-dev/countermark/internal/fabric/fabrictest"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// DAX can't write, but anything that isn't a DAX query is refused before
// it's sent.
func TestExecuteQueriesRefusesWrites(t *testing.T) {
	f := fabrictest.New(t)
	c, _ := client(f)
	_, err := c.ExecuteQueries(context.Background(), fabrictest.Workspace, fabrictest.Model, "DELETE FROM sales", "")
	var e *readonly.Error
	if !errors.As(err, &e) {
		t.Fatalf("got %v, want a readonly refusal", err)
	}
}
