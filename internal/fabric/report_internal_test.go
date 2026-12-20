// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"encoding/base64"
	"net/http"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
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
