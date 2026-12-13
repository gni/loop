package tool

import (
	"encoding/json"
	"maps"
	"slices"
)

var schemaPriorityKeys = []string{"path", "target_file", "targetFile", "file_path", "filePath", "file", "target", "command"}

func decodeSchema(data []byte, target any, fields ...string) (map[string]json.RawMessage, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	known := make(map[string]json.RawMessage)
	for _, field := range fields {
		if value, ok := raw[field]; ok {
			if field == "type" || field == "enum" {
				var scalar any
				_ = json.Unmarshal(value, &scalar)
				if field == "type" {
					if _, ok := scalar.(string); !ok {
						continue
					}
				} else {
					var values []string
					if json.Unmarshal(value, &values) != nil {
						continue
					}
				}
			}
			known[field] = value
			delete(raw, field)
		}
	}
	encoded, err := json.Marshal(known)
	if err != nil {
		return nil, err
	}
	return raw, json.Unmarshal(encoded, target)
}

func mergeSchema(data []byte, extra map[string]json.RawMessage) ([]byte, error) {
	if len(extra) == 0 {
		return data, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	maps.Copy(raw, extra)
	return json.Marshal(raw)
}

// MarshalJSON puts path and command arguments first. Other properties use
// alphabetical order, while other required keys keep their declared order.
func (s JSONSchema) MarshalJSON() ([]byte, error) {
	keys := make([]string, 0, len(s.Properties))
	required := make([]string, 0, len(s.Required))
	for _, key := range schemaPriorityKeys {
		if _, ok := s.Properties[key]; ok {
			keys = append(keys, key)
		}
		if slices.Contains(s.Required, key) {
			required = append(required, key)
		}
	}
	priority := len(keys)
	for key := range s.Properties {
		if !slices.Contains(schemaPriorityKeys, key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys[priority:])
	for _, key := range s.Required {
		if !slices.Contains(schemaPriorityKeys, key) {
			required = append(required, key)
		}
	}

	// Build one ordered object. Delegate quoting and nested schemas to JSON
	// encoders so integration-specific keys and constraints survive intact.
	kind, _ := json.Marshal(FirstNonEmpty(s.Type, "object"))
	out := append([]byte(`{"type":`), kind...)
	out = append(out, `,"properties":{`...)
	for i, key := range keys {
		value, err := s.Properties[key].MarshalJSON()
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out = append(out, ',')
		}
		name, _ := json.Marshal(key)
		out = append(out, name...)
		out = append(out, ':')
		out = append(out, value...)
	}
	out = append(out, '}')
	if len(required) > 0 {
		names, err := json.Marshal(required)
		if err != nil {
			return nil, err
		}
		out = append(out, `,"required":`...)
		out = append(out, names...)
	}
	return mergeSchema(append(out, '}'), s.Extra)
}

func (s *JSONSchema) UnmarshalJSON(data []byte) error {
	type plain JSONSchema
	var decoded plain
	extra, err := decodeSchema(data, &decoded, "type", "properties", "required")
	if err != nil {
		return err
	}
	*s = JSONSchema(decoded)
	s.Extra = extra
	return nil
}

func (s *SchemaProp) UnmarshalJSON(data []byte) error {
	type plain SchemaProp
	var decoded plain
	extra, err := decodeSchema(data, &decoded, "type", "description", "enum", "items", "properties", "required")
	if err != nil {
		return err
	}
	*s = SchemaProp(decoded)
	s.Extra = extra
	return nil
}

func (s SchemaProp) MarshalJSON() ([]byte, error) {
	type plain SchemaProp
	encoded, err := json.Marshal(plain(s))
	if err != nil {
		return nil, err
	}
	return mergeSchema(encoded, s.Extra)
}
