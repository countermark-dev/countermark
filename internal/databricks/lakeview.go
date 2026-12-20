// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package databricks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// Dashboard is an AI/BI dashboard (once called Lakeview) as
// GET /api/2.0/lakeview/dashboards/{dashboard_id} gives it. The draft is
// read; nothing is published or changed.
type Dashboard struct {
	ID          string `json:"dashboard_id"`
	DisplayName string `json:"display_name"`
	Path        string `json:"path"`
	WarehouseID string `json:"warehouse_id"`
	// Serialized is the dashboard's definition as JSON text, in the same
	// format as an exported .lvdash.json file.
	Serialized string `json:"serialized_dashboard"`
	Lifecycle  string `json:"lifecycle_state"` // ACTIVE or TRASHED
}

var (
	dashboardID    = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	dashboardInURL = regexp.MustCompile(`/dashboardsv3/([0-9a-fA-F]{32})(?:[/?#]|$)`)
)

// DashboardID reads a dashboard ID from what someone wrote: the ID itself,
// with or without dashes, or the dashboard's address in the browser.
func DashboardID(s string) (string, error) {
	s = strings.TrimSpace(s)
	if m := dashboardInURL.FindStringSubmatch(s); m != nil {
		return strings.ToLower(m[1]), nil
	}
	if id := strings.ReplaceAll(s, "-", ""); dashboardID.MatchString(id) {
		return strings.ToLower(id), nil
	}
	return "", fmt.Errorf("%q isn't a dashboard ID: it should be 32 letters and digits, like 01ef0123456789abcdef0123456789ab, or the dashboard's address", s)
}

// Dashboard reads a dashboard's draft: its name, warehouse and definition.
// It needs CAN READ (Can View) on the dashboard.
func (c *Client) Dashboard(ctx context.Context, id string) (*Dashboard, error) {
	id, err := DashboardID(id)
	if err != nil {
		return nil, err
	}
	var d Dashboard
	if err := c.call(ctx, http.MethodGet, "/api/2.0/lakeview/dashboards/"+id, nil, nil, &d); err != nil {
		return nil, err
	}
	if d.ID == "" {
		d.ID = id
	}
	return &d, nil
}

// lvDashboard is the part of a serialized dashboard Countermark reads.
type lvDashboard struct {
	Datasets []lvDataset `json:"datasets"`
	Pages    []lvPage    `json:"pages"`
}

type lvDataset struct {
	Name        string    `json:"name"`
	DisplayName string    `json:"displayName"`
	QueryLines  []string  `json:"queryLines"`
	Query       string    `json:"query"`
	Parameters  []lvParam `json:"parameters"`
	Catalog     string    `json:"catalog"`
	Schema      string    `json:"schema"`
}

func (d lvDataset) sql() string {
	if len(d.QueryLines) > 0 {
		return strings.Join(d.QueryLines, "")
	}
	return d.Query
}

func (d lvDataset) label() string {
	if d.DisplayName != "" {
		return d.DisplayName
	}
	return d.Name
}

type lvParam struct {
	DisplayName      string       `json:"displayName"`
	Keyword          string       `json:"keyword"`
	DataType         string       `json:"dataType"`
	ComplexType      string       `json:"complexType"` // MULTI or RANGE, empty for one value
	DefaultSelection *lvSelection `json:"defaultSelection"`
}

// lvSelection is a saved value: one or more values, or a range.
type lvSelection struct {
	Values *struct {
		DataType string    `json:"dataType"`
		Values   []lvValue `json:"values"`
	} `json:"values"`
	Range *struct {
		DataType string   `json:"dataType"`
		Min      *lvValue `json:"min"`
		Max      *lvValue `json:"max"`
	} `json:"range"`
}

type lvValue struct {
	Value string `json:"value"`
}

type lvPage struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	PageType    string `json:"pageType"` // PAGE_TYPE_CANVAS or PAGE_TYPE_GLOBAL_FILTERS
	Layout      []struct {
		Widget lvWidget `json:"widget"`
	} `json:"layout"`
}

func (p lvPage) label() string {
	if p.DisplayName != "" {
		return p.DisplayName
	}
	return p.Name
}

func (p lvPage) global() bool { return p.PageType == "PAGE_TYPE_GLOBAL_FILTERS" }

type lvWidget struct {
	Name    string `json:"name"`
	Queries []struct {
		Name  string  `json:"name"`
		Query lvQuery `json:"query"`
	} `json:"queries"`
	Spec *lvSpec `json:"spec"`
}

type lvQuery struct {
	DatasetName string `json:"datasetName"`
	Fields      []struct {
		Name       string `json:"name"`
		Expression string `json:"expression"`
	} `json:"fields"`
	Disaggregated bool            `json:"disaggregated"`
	Filters       json.RawMessage `json:"filters"`
	Parameters    []struct {
		Name    string `json:"name"`
		Keyword string `json:"keyword"`
	} `json:"parameters"`
}

func (q lvQuery) field(name string) (string, bool) {
	for _, f := range q.Fields {
		if f.Name == name {
			return f.Expression, true
		}
	}
	return "", false
}

type lvSpec struct {
	Version    int         `json:"version"`
	WidgetType string      `json:"widgetType"`
	Encodings  lvEncodings `json:"encodings"`
	Frame      struct {
		Title     string `json:"title"`
		ShowTitle bool   `json:"showTitle"`
	} `json:"frame"`
	Selection *struct {
		DefaultSelection *lvSelection `json:"defaultSelection"`
	} `json:"selection"`
}

type lvEncodings struct {
	Value   *lvEncoding  `json:"value"`
	X       *lvEncoding  `json:"x"`
	Y       *lvEncoding  `json:"y"`
	Color   *lvEncoding  `json:"color"`
	Angle   *lvEncoding  `json:"angle"`
	Columns []lvEncoding `json:"columns"`
	Fields  []lvEncoding `json:"fields"`
}

type lvEncoding struct {
	FieldName     string       `json:"fieldName"`
	DisplayName   string       `json:"displayName"`
	QueryName     string       `json:"queryName"`
	ParameterName string       `json:"parameterName"`
	Fields        []lvEncoding `json:"fields"`
	Format        *struct {
		Type string `json:"type"` // number-currency, number-percent, ...
	} `json:"format"`
}

func parseDashboard(serialized string) (*lvDashboard, error) {
	var d lvDashboard
	if strings.TrimSpace(serialized) == "" {
		return nil, fmt.Errorf("the dashboard's definition came back empty")
	}
	if err := json.Unmarshal([]byte(serialized), &d); err != nil {
		return nil, fmt.Errorf("can't read the dashboard's definition: %w", err)
	}
	return &d, nil
}
