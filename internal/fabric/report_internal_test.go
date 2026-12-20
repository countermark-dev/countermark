// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/pbir"
)

// Get Report Definition is a POST that reads; the client allows it, and
// still refuses the report endpoints that write.
func TestReportDefinitionIsTheOnlyReportPost(t *testing.T) {
	if err := readOnly(http.MethodPost, "https://api.fabric.microsoft.com/v1/workspaces/w/reports/r/getDefinition"); err != nil {
		t.Errorf("getDefinition refused: %v", err)
	}
	for _, p := range []string{"/v1/workspaces/w/reports/r/updateDefinition", "/v1/workspaces/w/reports", "/v1/workspaces/w/reports/r/getDefinition/x"} {
		if err := readOnly(http.MethodPost, "https://api.fabric.microsoft.com"+p); err == nil {
			t.Errorf("POST %s allowed", p)
		}
	}
}

// A model's definition says which column each hierarchy level shows, which
// tables are calculation groups, each column's type and each measure's unit.
func TestTMDLForReports(t *testing.T) {
	tmdl := "table Date\n\tdataCategory: Time\n\n\tcolumn Date\n\t\tdataType: dateTime\n\n\tcolumn 'Fiscal Year'\n\t\tdataType: string\n\n" +
		"\thierarchy 'Fiscal Calendar'\n\t\tlevel FY\n\t\t\tcolumn: 'Fiscal Year'\n\t\tlevel Day\n\t\t\tcolumn: Date\n"
	calc := "table 'Time Intelligence'\n\tcalculationGroup\n\t\tcalculationItem YTD = CALCULATE(SELECTEDMEASURE(), DATESYTD('Date'[Date]))\n\n\tcolumn Name\n\t\tdataType: string\n"
	sales := "table Sales\n\tmeasure Revenue = SUM(Sales[Amount])\n\t\tformatString: \\$#,0\n"
	var parts []Part
	for p, v := range map[string]string{"definition/tables/Date.tmdl": tmdl, "definition/tables/Time Intelligence.tmdl": calc, "definition/tables/Sales.tmdl": sales} {
		parts = append(parts, Part{Path: p, Payload: base64.StdEncoding.EncodeToString([]byte(v)), PayloadType: "InlineBase64"})
	}
	m, err := ParseTMDL(parts)
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := m.Level("Date", "Fiscal Calendar", "FY"); !ok || c != "Fiscal Year" {
		t.Errorf("level FY: %q %v", c, ok)
	}
	if _, ok := m.Level("Date", "Fiscal Calendar", "Month"); ok {
		t.Error("found a level that isn't there")
	}
	if !m.IsCalcGroup("Time Intelligence") || m.IsCalcGroup("Date") {
		t.Error("calculation group not told apart")
	}
	if m.ColumnType("Date", "Date") != "dateTime" || m.ColumnType("Date", "Nope") != "" {
		t.Error("column types")
	}
	if u, ok := m.MeasureUnitOf("Sales", "Revenue"); !ok || u != model.UnitCurrency {
		t.Errorf("unit %s %v", u, ok)
	}
}

// A report folder is read from disk the way Get Report Definition names its
// parts, from the .Report folder, the folder above it or the .pbip file.
func TestReadReportFolder(t *testing.T) {
	const sample = "../../testdata/report-visuals/sample"
	for _, p := range []string{sample + "/Sales.Report", sample, sample + "/Sales.pbip"} {
		dir, files, err := ReadReportFolder(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if !strings.HasSuffix(filepath.ToSlash(dir), "Sales.Report") {
			t.Errorf("%s: dir %s", p, dir)
		}
		for _, want := range []string{"definition.pbir", "definition/report.json", "definition/pages/pages.json", "definition/pages/overview/visuals/totalRevenue/visual.json"} {
			if _, ok := files[want]; !ok {
				t.Errorf("%s: no %s in %d files", p, want, len(files))
			}
		}
		rep, err := pbir.Parse(files)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Model.Path != "../Sales.SemanticModel" || len(rep.Pages) != 2 {
			t.Errorf("model %+v, %d pages", rep.Model, len(rep.Pages))
		}
		// The model folder beside it gives units and column types.
		tm, note := localModel(dir, rep.Model)
		if tm == nil {
			t.Fatal(note)
		}
		if u, ok := tm.MeasureUnitOf("Sales", "Revenue"); !ok || u != model.UnitCurrency {
			t.Errorf("unit %s %v", u, ok)
		}
		if tm.ColumnType("Date", "Year") != "int64" {
			t.Errorf("Year is %q", tm.ColumnType("Date", "Year"))
		}
	}

	// A legacy report, an empty folder and a model folder are refused.
	tmp := t.TempDir()
	legacy := filepath.Join(tmp, "Old.Report")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "report.json"), []byte(`{"sections":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, files, err := ReadReportFolder(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pbir.Parse(files); !errors.Is(err, pbir.ErrLegacy) {
		t.Errorf("legacy: %v", err)
	}
	if _, _, err := ReadReportFolder(t.TempDir()); err == nil || !strings.Contains(err.Error(), "isn't a Power BI project report folder") {
		t.Errorf("empty: %v", err)
	}
	if _, _, err := ReadReportFolder(""); err == nil || !strings.Contains(err.Error(), "path:") {
		t.Errorf("no path: %v", err)
	}
	// Two reports in one folder: say which to pick.
	two := t.TempDir()
	for _, n := range []string{"A.Report", "B.Report"} {
		_ = os.MkdirAll(filepath.Join(two, n), 0o755)
		_ = os.WriteFile(filepath.Join(two, n, "definition.pbir"), []byte(`{}`), 0o644)
	}
	if _, _, err := ReadReportFolder(two); err == nil || !strings.Contains(err.Error(), "A.Report, B.Report") {
		t.Errorf("two: %v", err)
	}
	// A report bound to a published model has no local definition.
	if tm, note := localModel(legacy, pbir.ModelRef{ID: "x"}); tm != nil || !strings.Contains(note, "api: true") {
		t.Errorf("published: %v %s", tm, note)
	}
}
