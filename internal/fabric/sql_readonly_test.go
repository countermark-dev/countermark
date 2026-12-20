// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"context"
	"errors"
	"testing"

	"github.com/countermark-dev/countermark/internal/readonly"
)

// A SQL endpoint query that writes is refused before the connection is used.
func TestSQLQueryRefusesWrites(t *testing.T) {
	_, err := (&dbRunner{}).Query(context.Background(), "UPDATE dbo.sales SET amount = 0")
	var e *readonly.Error
	if !errors.As(err, &e) {
		t.Fatalf("got %v, want a readonly refusal", err)
	}
}
