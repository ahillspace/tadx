package value

import (
	"bytes"
	"encoding/json"
)

// PulseMetricDatasourceMatches checks the optional server annotation against
// the datasource owned by the metric's definition.
func PulseMetricDatasourceMatches(spec map[string]any, luid string) bool {
	raw, exists := spec["datasource"]
	if !exists {
		return true
	}
	datasource, ok := raw.(map[string]any)
	return ok && datasource["id"] == luid
}

// SamePulseMetricSetting compares a specification field without changing either
// input. Only dimensional filters and their values are unordered.
func SamePulseMetricSetting(key string, saved, requested any) (bool, error) {
	normalize := func(setting any) ([]byte, error) {
		data, err := json.Marshal(setting)
		if err != nil || key != "filters" {
			return data, err
		}
		// Normalize an owned copy and preserve numeric values in extensions.
		var filters []any
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if err := decoder.Decode(&filters); err != nil {
			return nil, err
		}
		if err := NormalizePulseFilterArray(filters); err != nil {
			return nil, err
		}
		return json.Marshal(filters)
	}
	left, err := normalize(saved)
	if err != nil {
		return false, err
	}
	right, err := normalize(requested)
	return err == nil && bytes.Equal(left, right), err
}
