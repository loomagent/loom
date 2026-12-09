package loom_test

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"testing"

	"github.com/loomagent/loom"
)

func TestUserTransportsBusinessSchemaWithoutLosingConstraints(t *testing.T) {
	t.Parallel()

	// Given a host-owned schema beyond the declared-argument subset.
	raw := jsontext.Value(`{"type":"object","$defs":{"id":{"type":"integer","maximum":18446744073709551615}},"properties":{"id":{"$ref":"#/$defs/id"}},"additionalProperties":false}`)
	schema, err := loom.ExternalSchema(raw)
	if err != nil {
		t.Fatal(err)
	}
	// When sent to a provider, preserve every constraint and exact integer.
	encoded, err := jsonv2.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != string(raw) {
		t.Fatalf("schema changed: %s", encoded)
	}
	raw[0] = '['
	encoded, err = jsonv2.Marshal(schema)
	if err != nil || encoded[0] != '{' {
		t.Fatalf("caller mutated schema: %s %v", encoded, err)
	}
	// Then the subset validator must never pretend to validate this contract.
	if validateSchemaErr := loom.ValidateSchema(schema, map[string]any{"id": 1}); validateSchemaErr == nil {
		t.Fatal("external contract accepted by subset validator")
	}
	if validateSchemaErr := loom.ValidateSchema(&loom.Schema{Type: "object", Properties: map[string]*loom.Schema{"nested": schema}, ID: "", Schema: "", PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil}, map[string]any{}); validateSchemaErr == nil {
		t.Fatal("nested external contract accepted")
	}
	for _, invalid := range []string{`null`, `[]`, `{"type":"object","type":"string"}`, `{"x":"` + string([]byte{0xff}) + `"}`} {
		if _, externalSchemaErr := loom.ExternalSchema(jsontext.Value(invalid)); externalSchemaErr == nil {
			t.Fatalf("invalid schema accepted: %q", invalid)
		}
	}
}

func TestUserSchemaKeepsExactIntegerInProviderObject(t *testing.T) {
	t.Parallel()

	schema, err := loom.ExternalSchema(jsontext.Value(`{"type":"object","properties":{"id":{"const":9007199254740993}}}`))
	if err != nil {
		t.Fatal(err)
	}
	object, err := loom.StructuredSchemaObject(schema)
	if err != nil {
		t.Fatal(err)
	}
	value := object["properties"].(map[string]any)["id"].(map[string]any)["const"]
	if fmt.Sprint(value) != "9007199254740993" {
		t.Fatalf("provider rounded schema constraint: %v", value)
	}
}
