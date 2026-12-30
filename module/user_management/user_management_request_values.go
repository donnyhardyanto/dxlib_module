package user_management

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/utils"
)

// parameterValue is the value of a parameter of the request. ok is false when the endpoint does not declare the
// parameter, and when the request has no value of the type T for it.
func parameterValue[T any](aepr *api.DXAPIEndPointRequest, name string) (value T, ok bool) {
	p := aepr.ParameterValues[name]
	if p == nil {
		return value, false
	}
	value, ok = p.Value.(T)
	return value, ok
}

// useColumnNames gives a field of data the name of its column when it is one of columns (in small letters) with other
// capitals, or with the name of the table in front. A database can read such a name as the column itself (PostgreSQL does
// for capitals and refuses the table name), so a check that looks for the column must find it. Two fields for one column
// are answered 400.
func useColumnNames(aepr *api.DXAPIEndPointRequest, data utils.JSON, columns ...string) error {
	for _, name := range slices.Collect(maps.Keys(data)) {
		column := strings.ToLower(name[strings.LastIndex(name, ".")+1:])
		if column == name || !slices.Contains(columns, column) {
			continue
		}
		if _, twice := data[column]; twice {
			return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "FIELD_SENT_TWICE", "FIELD_SENT_TWICE:%s", column)
		}
		data[column] = data[name]
		delete(data, name)
	}
	return nil
}

// organizationTypesText is the JSON text of the organization types in the new values of a role. ok is false when there
// are none. An endpoint that declares the list gives a []string, and one that passes new through a []any.
func organizationTypesText(aepr *api.DXAPIEndPointRequest, newFieldValues utils.JSON) (text string, ok bool, err error) {
	var types []string
	switch v := newFieldValues["organization_types"].(type) {
	case []string:
		types = v
	case []any:
		types = make([]string, 0, len(v))
		for _, e := range v {
			s, isText := e.(string)
			if !isText {
				return "", false, aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "INVALID_ORGANIZATION_TYPES",
					"INVALID_ORGANIZATION_TYPES:%v is not a text", e)
			}
			types = append(types, s)
		}
	default:
		return "", false, nil
	}
	b, err := json.Marshal(types)
	return string(b), err == nil, err
}

// csvHeader is the header line of a bulk file without spaces around the names. A column without a name keeps its
// place, as "", and csvRow leaves it out.
func csvHeader(line []string) []string {
	header := make([]string, len(line))
	for i, name := range line {
		header[i] = strings.TrimSpace(name)
	}
	return header
}

// csvRow is the values of a line by the name of their column. A value that is empty or has no named column is left out.
func csvRow(header, line []string) map[string]any {
	row := map[string]any{}
	for i, value := range line {
		if i >= len(header) {
			break
		}
		if value = strings.TrimSpace(value); value != "" && header[i] != "" {
			row[header[i]] = value
		}
	}
	return row
}
