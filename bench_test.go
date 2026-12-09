package loom_test

import (
	jsonv2 "encoding/json/v2"
	"testing"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/internal/toolcontract"
)

// The contract decode and the handle reads sit on the path of every tool call, so their
// cost is worth a number. In particular the declared-name check on Get and Present has to
// stay cheaper than the work it guards.

func BenchmarkArgsContractDecode(b *testing.B) {
	contract := loom.MustArgsContract("web_search",
		loom.String("query").Required().MinLen(1).MaxLen(200).Desc("Query."),
		loom.Enum("type", "search", "news").Desc("Type."),
		loom.Date("date_from").Desc("Lower bound."),
		loom.Date("date_to").Desc("Upper bound."),
		loom.Uint("limit").Max(20).Desc("Limit."),
	)
	raw := `{"query":"golang generics","type":"search","date_from":"2026-08-17","date_to":"2026-08-18","limit":10}`
	b.ReportAllocs()
	for b.Loop() {
		if _, err := contract.Decode(raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkArgRead(b *testing.B) {
	query := loom.String("query").Required().Desc("Query.")
	limit := loom.Uint("limit").Desc("Limit.")
	contract := loom.MustArgsContract("t", query, limit)
	args, err := contract.Decode(`{"query":"golang generics","limit":10}`)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if query.Get(args) == "" || !query.Present(args) || limit.Get(args) != 10 {
			b.Fatal("read failed")
		}
	}
}

// ValidateSchema compiles the schema on every call, so these three benchmarks separate the
// costs a caller pays: compiling, marshaling the value, and walking it. The middle one is
// what a cache would remove; the last is the floor underneath it.

func benchSchema() *loom.Schema {
	minimum, maximum := 0.0, 20.0
	minLength, maxLength, minItems := 1, 200, 1
	strict := false
	return &loom.Schema{
		Type: "object",
		Properties: map[string]*loom.Schema{
			"query": {Type: "string", MinLength: &minLength, MaxLength: &maxLength, Pattern: notBlankPattern, ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil},
			"mode":  {Type: "string", Enum: []any{"fast", "slow"}, ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil},
			"day":   {Type: "string", Format: "date", Pattern: formatPattern("date"), ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil},
			"limit": {Type: "integer", Minimum: &minimum, Maximum: &maximum, ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil},
			"tags":  {Type: "array", Items: &loom.Schema{Type: "string", ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, Items: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MinItems: nil, MaxItems: nil, UniqueItems: false, Description: "", Examples: nil}, MinItems: &minItems, UniqueItems: true, ID: "", Schema: "", Properties: nil, PropertyOrder: nil, Required: nil, AdditionalProperties: nil, AllOf: nil, Enum: nil, Const: nil, Format: "", Pattern: "", Minimum: nil, Maximum: nil, ExclusiveMinimum: nil, ExclusiveMaximum: nil, MinLength: nil, MaxLength: nil, MaxItems: nil, Description: "", Examples: nil},
		},
		Required:             []string{"query"},
		AdditionalProperties: &strict,
		ID:                   "",
		Schema:               "",
		PropertyOrder:        nil,
		Items:                nil,
		AllOf:                nil,
		Enum:                 nil,
		Const:                nil,
		Format:               "",
		Pattern:              "",
		Minimum:              nil,
		Maximum:              nil,
		ExclusiveMinimum:     nil,
		ExclusiveMaximum:     nil,
		MinLength:            nil,
		MaxLength:            nil,
		MinItems:             nil,
		MaxItems:             nil,
		UniqueItems:          false,
		Description:          "",
		Examples:             nil,
	}
}

func benchValue() map[string]any {
	return map[string]any{
		"query": "golang generics",
		"mode":  "fast",
		"day":   "2026-08-17",
		"limit": 10,
		"tags":  []any{"a", "b"},
	}
}

func BenchmarkValidateSchema(b *testing.B) {
	schema := benchSchema()
	b.ReportAllocs()
	for b.Loop() {
		if err := loom.ValidateSchema(schema, benchValue()); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCompileValidationSchema(b *testing.B) {
	schema := benchSchema()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := toolcontract.Compile(schema); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkValidatorValidate(b *testing.B) {
	validator, err := toolcontract.Compile(benchSchema())
	if err != nil {
		b.Fatal(err)
	}
	raw, err := jsonv2.Marshal(benchValue())
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if failure := validator.Validate(raw); failure != nil {
			b.Fatal(failure)
		}
	}
}

// The third cost inside ValidateSchema, so the split is measured rather than inferred.
func BenchmarkValidateSchemaMarshal(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := jsonv2.Marshal(benchValue()); err != nil {
			b.Fatal(err)
		}
	}
}
