package agent

import "encoding/json"

func jsonString(obj map[string]json.RawMessage, field string) string {
	raw, ok := obj[field]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

func firstJSONString(obj map[string]json.RawMessage, fields ...string) string {
	for _, field := range fields {
		if s := jsonString(obj, field); s != "" {
			return s
		}
	}
	return ""
}
