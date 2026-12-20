// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package trust

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/countermark-dev/countermark/internal/demo"
	"github.com/countermark-dev/countermark/internal/model"
)

func TestFileSHA256(t *testing.T) {
	dir := t.TempDir()
	lf, crlf := filepath.Join(dir, "lf.yaml"), filepath.Join(dir, "crlf.yaml")
	os.WriteFile(lf, []byte("version: 1\nagent: x\n"), 0o600)
	os.WriteFile(crlf, []byte("version: 1\r\nagent: x\r\n"), 0o600)
	a, err1 := FileSHA256(lf)
	b, err2 := FileSHA256(crlf)
	if err1 != nil || err2 != nil || a == "" || a != b {
		t.Errorf("a checkout with Windows line endings hashes differently: %s %s %v %v", a, b, err1, err2)
	}
	if h, err := FileSHA256(filepath.Join(dir, "missing")); h != "" || err != nil {
		t.Errorf("missing file: %q %v", h, err)
	}
}

// TestFingerprintAndRecheck runs the demo, fingerprints its data twice,
// changes one value and one verdict, and checks each is named.
func TestFingerprintAndRecheck(t *testing.T) {
	ctx := context.Background()
	p, err := demo.Prepare(ctx, demo.Quick, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	was := Fingerprint(ctx, demo.NewEngine(), p.Tests)
	now := Fingerprint(ctx, demo.NewEngine(), p.Tests)
	if len(was) == 0 || len(CompareData(was, now)) != 0 {
		t.Fatalf("same data, different fingerprints: %d tables, %v", len(was), CompareData(was, now))
	}
	for _, d := range was {
		if d.SHA256 == "" || len(d.Values) == 0 {
			t.Errorf("table %s has an empty fingerprint", d.Table)
		}
	}
	v := *now[0].Values[0].Value + 1
	now[0].Values[0].Value = &v
	was = append(was, model.DataPrint{Table: "returns", Values: []model.MeasureValue{{Measure: "rows", Value: &v}}})
	ch := CompareData(was, now)
	if len(ch) < 2 || ch[0].Table != was[0].Table || ch[0].Was == ch[0].Now {
		t.Errorf("changes: %+v", ch)
	}
	var notChecked bool
	for _, c := range ch {
		notChecked = notChecked || c.Now == "not checked"
	}
	if !notChecked {
		t.Error("a measure missing from the new fingerprint isn't named")
	}

	r, _ := p.Run(ctx, demo.RunOptions{Version: "test"})
	sc, checked, wrong := Recheck(r)
	if sc != r.Score || checked == 0 || len(wrong) != 0 {
		t.Fatalf("clean recheck: %d (report %d), %d checked, %v", sc, r.Score, checked, wrong)
	}
	for i := range r.Results {
		if r.Results[i].Verdict == "pass" && r.Results[i].Got.Num != nil {
			r.Results[i].Got = model.NumAnswer(*r.Results[i].Got.Num*2 + 7)
			break
		}
	}
	if _, _, wrong := Recheck(r); len(wrong) != 1 {
		t.Errorf("a changed answer wasn't caught: %v", wrong)
	}
}
