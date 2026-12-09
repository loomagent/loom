package loom

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/loomagent/loom/internal/schema"
	"github.com/loomagent/loom/internal/toolcontract"
)

var errMultipleJSONValues = errors.New("multiple JSON values")

// readStrictJSON reads exactly one JSON value. Tool arguments and structured
// output both require the whole payload to be one value, so trailing content is
// an error rather than something to trim.
func readStrictJSON(input string) (jsontext.Value, error) {
	decoder := jsontext.NewDecoder(strings.NewReader(input))
	raw, err := decoder.ReadValue()
	if err != nil {
		return nil, err
	}
	raw = raw.Clone()
	if _, readValueErr := decoder.ReadValue(); readValueErr == nil {
		return nil, errMultipleJSONValues
	} else if !errors.Is(readValueErr, io.EOF) {
		return nil, readValueErr
	}
	return raw, nil
}

func compileValidationSchema(s *Schema) (*toolcontract.Validator, error) {
	return toolcontract.Compile(s)
}

// ValidateSchema reports whether value satisfies schema. It is the check Loom
// applies to tool arguments, structured output, and declared examples.
//
// It compiles schema on every call, which is about half of a check's cost: see
// BenchmarkValidateSchema against BenchmarkValidatorValidate. That is deliberate. A schema
// is a plain value its caller may edit, so caching a compiled form against it would validate
// against a shape the caller has since changed.
func ValidateSchema(schema *Schema, value any) error {
	if schema == nil {
		return nil
	}
	validator, err := compileValidationSchema(schema)
	if err != nil {
		return err
	}
	data, err := jsonv2.Marshal(value)
	if err != nil {
		return err
	}
	if failure := validator.Validate(jsontext.Value(data)); failure != nil {
		return failure
	}
	return nil
}

// cloneSchema deep-copies a schema. A contract hands its schema to callers that
// may mutate it, and those writes must not reach the schema the contract
// validates against, nor race with concurrent calls.
func cloneSchema(schema *Schema) *Schema {
	if schema == nil {
		return nil
	}
	clone := *schema
	clone.PropertyOrder = slices.Clone(schema.PropertyOrder)
	clone.Required = slices.Clone(schema.Required)
	clone.Enum = slices.Clone(schema.Enum)
	clone.Examples = slices.Clone(schema.Examples)
	clone.Items = cloneSchema(schema.Items)
	if schema.Properties != nil {
		clone.Properties = make(map[string]*Schema, len(schema.Properties))
		for name, property := range schema.Properties {
			clone.Properties[name] = cloneSchema(property)
		}
	}
	return &clone
}

func schemaHasType(schema *Schema, want string) bool {
	return schema != nil && schema.Type == want
}

// ExternalSchema wraps a complete JSON Schema already validated by the host.
// It preserves keywords outside Loom's declared-argument subset for transport.
// ValidateSchema refuses it; hosts must validate inputs and outputs themselves.
func ExternalSchema(data jsontext.Value) (*Schema, error) { return schema.External(data) }
