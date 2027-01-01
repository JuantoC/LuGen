//go:build integration

package llm_test

import (
	"strings"
	"testing"
)

// exhausted is what claude -p prints, along with exit code 1, when it uses up its own retries without meeting the
// schema. It has the fields measured with 2.1.358 that matter here, and no result nor structured_output; the text of
// errors is of the test.
func exhausted(isError, cause string) string {
	return `{"type":"result","subtype":"error_max_structured_output_retries","is_error":` + isError +
		`,"errors":["` + cause + `"]}` + "\n"
}

func TestCA1_RetriesUsedUpAreAQuestionWithoutAnswer(t *testing.T) {
	for _, tc := range []struct{ name, isError, exit string }{
		{"as measured", "true", "exit 1"},
		{"exit code 0", "true", "exit 0"},
		{"is_error false", "false", "exit 1"},
		{"is_error false and exit code 0", "false", "exit 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := installClaude(t, exhausted(tc.isError, "no valid output"), readText, printOut, tc.exit)
			ask(t.Context(), longTimeout, question()).assertNoAnswer(t)
			fake.assertRuns(t, 1)
		})
	}
}

// otherSubtypes are fragments of the envelope; an empty one leaves the field out.
func otherSubtypes() map[string]string {
	return map[string]string{
		"error_during_execution": `"subtype":"error_during_execution",`,
		"error_max_turns":        `"subtype":"error_max_turns",`,
		"success":                `"subtype":"success",`,
		"null":                   `"subtype":null,`,
		"absent":                 "",
	}
}

func TestCA2_AnyOtherSubtypeDoesNotHideTheAnswer(t *testing.T) {
	for name, subtype := range otherSubtypes() {
		t.Run(name, func(t *testing.T) {
			installClaude(t, `{`+subtype+`"is_error":false,"structured_output":{"score":4}}`, readText, printOut)
			if got := askWithoutError(t, question()); strings.TrimSpace(string(got)) != `{"score":4}` {
				t.Errorf("Ask answer = %s, want {\"score\":4}", got)
			}
		})
	}
}

func TestCA2_AnyOtherSubtypeWithAnErrorIsUnavailable(t *testing.T) {
	for name, subtype := range otherSubtypes() {
		t.Run(name, func(t *testing.T) {
			installClaude(t, `{`+subtype+`"is_error":true,"errors":["it broke"]}`, readText, printOut, "exit 1")
			ask(t.Context(), longTimeout, question()).assertUnavailable(t)
		})
	}
}

func TestCA3_TheErrorsOfTheEnvelopeStayOutOfTheError(t *testing.T) {
	for _, exit := range []string{"exit 1", "exit 0"} {
		t.Run(exit, func(t *testing.T) {
			installClaude(t, exhausted("true", "invalid value: "+foreign), readText, printOut, exit)
			got := ask(t.Context(), longTimeout, question())
			got.assertNoAnswer(t)
			got.assertHides(t, foreign, "invalid value")
		})
	}
}
