package filter

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/JuantoC/LuGen/internal/core/llm"
)

const maxReasonLength = 200

type judgment struct {
	kind    string
	score   int
	repeats bool
	reason  string
}

func validKinds() []string {
	return []string{
		"discovery", "exploration", "technology", "explainer", "recap", "announcement", "administrative", "other",
	}
}

func validScores() []int {
	return []int{1, 2, 3, 4, 5}
}

func judgmentSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"kind", "score", "repeats", "reason"},
		"properties": map[string]any{
			"kind":    map[string]any{"type": "string", "enum": validKinds()},
			"score":   map[string]any{"type": "integer", "enum": validScores()},
			"repeats": map[string]any{"type": "boolean"},
			"reason":  map[string]any{"type": "string"},
		},
	}
}

// writtenJudgment has a pointer only where the zero value of a missing field would be a valid answer.
type writtenJudgment struct {
	Kind    string `json:"kind"`
	Score   int    `json:"score"`
	Repeats *bool  `json:"repeats"`
	Reason  string `json:"reason"`
}

// parseJudgment never quotes the answer in its errors: the article could have dictated it.
func parseJudgment(answer json.RawMessage) (judgment, error) {
	var written writtenJudgment
	if json.Unmarshal(answer, &written) != nil {
		return judgment{}, fmt.Errorf("%w: it is not an object with fields of the right type", llm.ErrNoAnswer)
	}
	if problem := written.problem(); problem != "" {
		return judgment{}, fmt.Errorf("%w: %s", llm.ErrNoAnswer, problem)
	}
	return judgment{written.Kind, written.Score, *written.Repeats, written.Reason}, nil
}

func (w writtenJudgment) problem() string {
	for _, field := range []struct {
		valid   bool
		problem string
	}{
		{slices.Contains(validKinds(), w.Kind), "kind is missing or not in the list"},
		{slices.Contains(validScores(), w.Score), "score is missing or out of range"},
		{w.Repeats != nil, "repeats is missing"},
		{isValidReason(w.Reason), "reason is blank, too long or not storable"},
	} {
		if !field.valid {
			return field.problem
		}
	}
	return ""
}

// isValidReason rejects NUL because Postgres does not store it in a TEXT.
func isValidReason(reason string) bool {
	return strings.TrimSpace(reason) != "" &&
		utf8.RuneCountInString(reason) <= maxReasonLength &&
		!strings.ContainsRune(reason, 0)
}
