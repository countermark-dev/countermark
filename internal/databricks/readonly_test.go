// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"context"
	"errors"
	"testing"

	"github.com/countermark-dev/countermark/internal/databricks/databrickstest"
	"github.com/countermark-dev/countermark/internal/readonly"
)

// A statement that writes is refused before it's sent.
func TestExecuteRefusesWrites(t *testing.T) {
	f := databrickstest.New(t)
	c := client(f)
	_, err := c.Execute(context.Background(), databrickstest.Warehouse, "DELETE FROM `main`.`sales`.`returns`")
	var e *readonly.Error
	if !errors.As(err, &e) {
		t.Fatalf("got %v, want a readonly refusal", err)
	}
}
