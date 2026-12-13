package cli

import "testing"

// Only init, gen and doctor may ask for Fabric's write permissions.
func TestOnlySourceCommandsAskForWrite(t *testing.T) {
	for cmd, want := range map[string]bool{"init": true, "gen": true, "doctor": true, "run": false, "report": false, "diff": false, "demo": false} {
		if asksForWrite(cmd) != want {
			t.Errorf("%s: %v", cmd, !want)
		}
	}
}
