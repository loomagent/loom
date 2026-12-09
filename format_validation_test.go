package loom_test

import (
	jsonv2 "encoding/json/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/loomagent/loom"
)

// TestFormatCases runs the specification's own cases for the four formats Loom's helpers cover.
//
// They live under optional/ in the suite because the specification makes format an annotation,
// asserted only by an implementation that opts into the format-assertion vocabulary. Loom
// follows the specification in ValidateSchema, which asserts no format, and asserts these one
// layer up in the contract, next to the shape pattern that already passed.
func TestFormatCases(t *testing.T) {
	t.Parallel()
	builders := map[string]func(string) *loom.StringArg{
		"date":      loom.Date,
		"time":      loom.Time,
		"date-time": loom.DateTime,
		"uuid":      loom.UUID,
	}
	for format, build := range builders {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			var run, skipped int
			for _, group := range loadFormatFixtures(t, format) {
				for _, testCase := range group.Tests {
					// A format does not constrain a non-string, which a contract says with
					// type: string before any format check runs.
					value, ok := testCase.Data.(string)
					if !ok {
						skipped++
						continue
					}
					run++
					checkFormatCase(t, format, build, value, testCase)
				}
			}
			t.Logf("format cases: run=%d skipped(non-string)=%d", run, skipped)
		})
	}
}

type formatFixtureCase struct {
	Description string `json:"description"`
	Data        any    `json:"data"`
	Valid       bool   `json:"valid"`
}

type formatFixtureGroup struct {
	Tests []formatFixtureCase `json:"tests"`
}

func loadFormatFixtures(t *testing.T, format string) []formatFixtureGroup {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "format", format+".json"))
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var groups []formatFixtureGroup
	if unmarshalErr := jsonv2.Unmarshal(data, &groups); unmarshalErr != nil {
		t.Fatalf("decode fixtures: %v", unmarshalErr)
	}
	return groups
}

func checkFormatCase(t *testing.T, format string, build func(string) *loom.StringArg, value string, testCase formatFixtureCase) {
	t.Helper()
	field := build("f")
	contract := loom.MustArgsContract("format_case", field)
	arguments, marshalErr := jsonv2.Marshal(map[string]any{"f": value})
	if marshalErr != nil {
		t.Fatalf("marshal case: %v", marshalErr)
	}
	_, decodeErr := contract.Decode(string(arguments))
	if got := decodeErr == nil; got != testCase.Valid {
		t.Errorf("%s: %q accepted=%v, want %v (%s)", format, value, got, testCase.Valid, testCase.Description)
	}
}
