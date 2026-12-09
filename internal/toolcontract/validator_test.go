package toolcontract_test

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"testing"

	"github.com/loomagent/loom/internal/schema"
	"github.com/loomagent/loom/internal/toolcontract"
)

func compileJSON(t *testing.T, raw string) *toolcontract.Validator {
	t.Helper()
	var s schema.Schema
	if err := jsonv2.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatalf("decode schema: %v", err)
	}
	validator, err := toolcontract.Compile(&s)
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	return validator
}

// Instance numbers keep their exact text, so integer detection must not be
// fooled by the float64 rounding that a decoded schema value would suffer.
func TestValidateKeepsExactIntegers(t *testing.T) {
	t.Parallel()

	validator := compileJSON(t, `{
		"type":"object",
		"properties":{"id":{"type":"integer"}},
		"required":["id"],
		"additionalProperties":false
	}`)
	if err := validator.Validate(jsontext.Value(`{"id":9007199254740993}`)); err != nil {
		t.Fatalf("exact integer rejected: %v", err)
	}
	validationErr := validator.Validate(jsontext.Value(`{"id":1.5,"extra":true}`))
	if validationErr == nil {
		t.Fatal("invalid arguments accepted")
	}
	assertViolation(t, validationErr.Violations, "id", "type_mismatch")
	assertViolation(t, validationErr.Violations, "", "additional_property_mismatch")
}

func TestValidateReportsEveryViolation(t *testing.T) {
	t.Parallel()

	validator := compileJSON(t, `{
		"type":"object",
		"properties":{
			"name":{"type":"string","minLength":2},
			"limit":{"type":"integer","minimum":1,"maximum":9}
		},
		"required":["name","limit"],
		"additionalProperties":false
	}`)
	validationErr := validator.Validate(jsontext.Value(`{"name":"a","limit":0,"extra":1}`))
	if validationErr == nil {
		t.Fatal("invalid arguments accepted")
	}
	assertViolation(t, validationErr.Violations, "name", "string_too_short")
	assertViolation(t, validationErr.Violations, "limit", "value_below_minimum")
	assertViolation(t, validationErr.Violations, "", "additional_property_mismatch")
}

func TestValidateReportsMissingRequiredAndConstMismatch(t *testing.T) {
	t.Parallel()

	validator := compileJSON(t, `{
		"type":"object",
		"properties":{"kind":{"const":"a"}},
		"required":["kind"],
		"additionalProperties":false
	}`)
	validationErr := validator.Validate(jsontext.Value(`{"kind":"b"}`))
	if validationErr == nil {
		t.Fatal("invalid arguments accepted")
	}
	assertViolation(t, validationErr.Violations, "kind", "const_mismatch")

	validationErr = validator.Validate(jsontext.Value(`{}`))
	if validationErr == nil {
		t.Fatal("missing required argument accepted")
	}
	// The object pointer is empty; the property name is attached later, when the
	// violation is turned into a field diagnostic.
	assertViolation(t, validationErr.Violations, "", "missing_required_property")
}

// A keyword Loom does not model must not decode: a silently dropped
// constraint would validate as if it were absent.
func TestSchemaRejectsUnknownKeyword(t *testing.T) {
	t.Parallel()

	var s schema.Schema
	if err := jsonv2.Unmarshal([]byte(`{"type":"object","$ref":"#/$defs/x"}`), &s); err == nil {
		t.Fatal("decoded a schema that uses an unsupported keyword")
	}
}

func TestViolationFieldDecodesJSONPointer(t *testing.T) {
	t.Parallel()

	violation := toolcontract.Violation{JSONPointer: "/nested/a~1b/~0name", Keyword: "", Code: "", Params: nil}
	if got, want := violation.Field(), "nested.a/b.~name"; got != want {
		t.Fatalf("Field() = %q, want %q", got, want)
	}
}

// Patterns are compiled once, at Compile time: an invalid pattern fails Compile
// rather than a later Validate, and a valid one is enforced by Validate.
func TestCompileCompilesPatterns(t *testing.T) {
	t.Parallel()

	var invalid schema.Schema
	if err := jsonv2.Unmarshal([]byte(`{"type":"string","pattern":"("}`), &invalid); err != nil {
		t.Fatalf("decode schema: %v", err)
	}
	if _, err := toolcontract.Compile(&invalid); err == nil {
		t.Fatal("Compile accepted an invalid pattern")
	}
	validator := compileJSON(t, `{
		"type":"object",
		"properties":{"q":{"type":"string","pattern":"^SRC-\\d+$"}},
		"required":["q"]
	}`)
	if err := validator.Validate(jsontext.Value(`{"q":"SRC-12"}`)); err != nil {
		t.Fatalf("matching value rejected: %v", err)
	}
	validationErr := validator.Validate(jsontext.Value(`{"q":"other"}`))
	if validationErr == nil {
		t.Fatal("value outside the pattern accepted")
	}
}

func BenchmarkValidatePattern(b *testing.B) {
	var s schema.Schema
	if err := jsonv2.Unmarshal([]byte(`{
		"type":"object",
		"properties":{"q":{"type":"string","pattern":"^SRC-\\d+$"}},
		"required":["q"],
		"additionalProperties":false
	}`), &s); err != nil {
		b.Fatal(err)
	}
	validator, err := toolcontract.Compile(&s)
	if err != nil {
		b.Fatal(err)
	}
	raw := jsontext.Value(`{"q":"SRC-123"}`)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := validator.Validate(raw); err != nil {
			b.Fatal(err)
		}
	}
}

// Objects compare equal regardless of key order, and numbers compare by value:
// the same value must not be judged different because it was written
// differently. Text comparison would fail both, and map key order in
// encoding/json/v2 is not even stable. Observed through "const".
func TestConstIsOrderAndNumberInsensitive(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		expected, got string
		equal         bool
	}{
		{"key order", `{"a":1,"b":2}`, `{"b":2,"a":1}`, true},
		{"number forms", `1.0`, `1`, true},
		{"exponent", `1e0`, `1`, true},
		{"nested", `[{"a":1.0}]`, `[{"a":1}]`, true},
		{"different value", `{"a":1}`, `{"a":2}`, false},
		{"array order matters", `[1,2]`, `[2,1]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			validator := compileJSON(t, `{"const":`+tc.expected+`}`)
			validationErr := validator.Validate(jsontext.Value(tc.got))
			if got := validationErr == nil; got != tc.equal {
				t.Fatalf("const %s matches %s = %v, want %v (%v)", tc.expected, tc.got, got, tc.equal, validationErr)
			}
			if !tc.equal {
				assertViolation(t, validationErr.Violations, "", "const_mismatch")
			}
		})
	}
}

func assertViolation(t *testing.T, violations []toolcontract.Violation, field, code string) {
	t.Helper()
	for _, violation := range violations {
		if violation.Field() == field && violation.Code == code {
			return
		}
	}
	t.Fatalf("violations = %#v, want field %q code %q", violations, field, code)
}
