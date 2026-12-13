package tool

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestSchemaArgumentOrder(t *testing.T) {
	schema := JSONSchema{
		Properties: map[string]SchemaProp{"z": {}, "command": {}, "a": {}, "path": {}},
		Required:   []string{"z", "command", "a", "path"},
	}
	got, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"type":"object","properties":{"path":{},"command":{},"a":{},"z":{}},"required":["path","command","z","a"]}`
	if string(got) != want {
		t.Fatalf("unexpected parameter order: %s", got)
	}
	if !reflect.DeepEqual(schema.Required, []string{"z", "command", "a", "path"}) {
		t.Fatal("marshaling reordered the original schema")
	}
}

func TestSchemaPreservesIntegrationConstraints(t *testing.T) {
	const input = `{"type":"object","additionalProperties":false,"properties":{
		"status\"code":{"type":["string","null"],"pattern":"^[A-Z]+$"},
		"items":{"type":"array","items":{"type":"integer","minimum":1}}
	}}`
	var schema JSONSchema
	if err := json.Unmarshal([]byte(input), &schema); err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var before, after any
	if err := json.Unmarshal([]byte(input), &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(wire, &after); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("plugin schema changed: %s", wire)
	}
}
