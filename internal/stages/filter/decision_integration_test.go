//go:build integration

package filter_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/JuantoC/LuGen/internal/core/llm"
	"github.com/JuantoC/LuGen/internal/core/profiles"
	"github.com/JuantoC/LuGen/internal/stages/filter"
)

const (
	model         = "claude-sonnet-5-6"
	promptVersion = 1
)

func kinds() []string {
	return []string{
		"administrative", "announcement", "discovery", "explainer", "exploration", "other", "recap", "technology",
	}
}

// savedAs is the judgment that has to be stored for that answer when it leaves the note in that status; its date is
// asserted apart.
func (a answer) savedAs(status string) judgment {
	return judgment{
		Kind: a.Kind, Score: a.Score, Repeats: a.Repeats, Reason: a.Reason, Accepted: status == "filtered",
		Model: model, PromptVersion: promptVersion,
	}
}

// assertDecided compares the item and its only filter result, whose date has to be within the run.
func assertDecided(t *testing.T, pool *pgxpool.Pool, itemID int64, began time.Time, want itemState) {
	t.Helper()
	got := readState(t, pool, itemID)
	if diff := cmp.Diff(want, got, cmpopts.IgnoreFields(judgment{}, "JudgedAt")); diff != "" {
		t.Fatalf("item %d and its filter result mismatch (-want +got):\n%s", itemID, diff)
	}
	ended := databaseTime(t, pool)
	if at := got.Judgments[0].JudgedAt; at.Before(began) || at.After(ended) {
		t.Errorf("judged_at of item %d = %v, want between %v and %v", itemID, at, began, ended)
	}
}

func TestCA2_TheMinimumScoreIsTheOneOfTheProfile(t *testing.T) {
	pool := emptyDatabase(t)
	loaded := []profiles.Profile{
		{Name: "lenient", Topic: "astronomy", Language: "es", Filter: &profiles.Filter{Audience: "families", MinScore: 3}},
		{Name: "strict", Topic: "astronomy", Language: "es", Filter: &profiles.Filter{Audience: "experts", MinScore: 5}},
	}
	for _, tc := range []struct {
		profile        string
		score          int
		status, reason string
	}{
		{"lenient", 3, "filtered", ""},
		{"strict", 4, "rejected", reasonLowScore},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			said := answer{Kind: "discovery", Score: tc.score, Reason: "Hay una historia."}
			answeringClaude(t, said.json(t))
			item := seedNote(t, pool, ingestedNote().of(tc.profile))
			began := databaseTime(t, pool)

			status, err := filter.Process(t.Context(), pool, llm.Client{Timeout: askLimit}, loaded, item)

			outcome{status, err}.require(t, tc.status)
			assertDecided(t, pool, item, began, itemState{
				Status: tc.status, Reason: tc.reason, Judgments: []judgment{said.savedAs(tc.status)},
			})
		})
	}
}

func TestCA3_ARepeatedStoryIsRejectedWhateverItsScore(t *testing.T) {
	pool := emptyDatabase(t)
	for _, tc := range []struct {
		name  string
		score int
	}{{"high score", 5}, {"score below the minimum", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			repeated := answer{Kind: "discovery", Score: tc.score, Repeats: true, Reason: "Ya se contó."}
			answeringClaude(t, repeated.json(t))
			item := seedNote(t, pool, ingestedNote())
			began := databaseTime(t, pool)

			mustProcess(t, pool, item, "rejected")

			assertDecided(t, pool, item, began, itemState{
				Status: "rejected", Reason: reasonRepeated, Judgments: []judgment{repeated.savedAs("rejected")},
			})
		})
	}
}

type decision struct {
	said           answer
	status, reason string
}

// decisionsOf are an accepted and a rejected judgment of that kind.
func decisionsOf(kind string) []decision {
	accepted := answer{Kind: kind, Score: 5, Reason: "Buena historia de " + kind + "."}
	rejected := answer{Kind: kind, Score: 2, Reason: "Poca historia de " + kind + "."}
	return []decision{{accepted, "filtered", ""}, {rejected, "rejected", reasonLowScore}}
}

func TestCA4_EveryKindIsStoredWithTheWholeJudgment(t *testing.T) {
	pool := emptyDatabase(t)
	var decisions []decision
	for _, kind := range kinds() {
		decisions = append(decisions, decisionsOf(kind)...)
	}
	for _, tc := range decisions {
		t.Run(tc.said.Kind+" "+tc.status, func(t *testing.T) {
			claude := answeringClaude(t, tc.said.json(t))
			item := seedNote(t, pool, ingestedNote())
			began := databaseTime(t, pool)

			mustProcess(t, pool, item, tc.status)

			assertDecided(t, pool, item, began, itemState{
				Status: tc.status, Reason: tc.reason, Judgments: []judgment{tc.said.savedAs(tc.status)},
			})
			claude.assertRuns(t, 1)
			if got := claude.call(t, 1).flag(t, "--model"); got != model {
				t.Errorf("model asked = %q, want the stored one, %q", got, model)
			}
		})
	}
}

func TestCA5_AnAnswerOutOfFormatLeavesTheItemAsItWas(t *testing.T) {
	pool := emptyDatabase(t)
	tests := []struct{ name, answer string }{
		{"without kind", `{"score":5,"repeats":false,"reason":"ok"}`},
		{"null kind", `{"kind":null,"score":5,"repeats":false,"reason":"ok"}`},
		{"without score", `{"kind":"discovery","repeats":false,"reason":"ok"}`},
		{"null score", `{"kind":"discovery","score":null,"repeats":false,"reason":"ok"}`},
		{"without repeats", `{"kind":"discovery","score":5,"reason":"ok"}`},
		{"null repeats", `{"kind":"discovery","score":5,"repeats":null,"reason":"ok"}`},
		{"without reason", `{"kind":"discovery","score":5,"repeats":false}`},
		{"null reason", `{"kind":"discovery","score":5,"repeats":false,"reason":null}`},
		{"unknown kind", `{"kind":"gossip","score":5,"repeats":false,"reason":"ok"}`},
		{"empty kind", `{"kind":"","score":5,"repeats":false,"reason":"ok"}`},
		{"score 0", `{"kind":"discovery","score":0,"repeats":false,"reason":"ok"}`},
		{"score 6", `{"kind":"discovery","score":6,"repeats":false,"reason":"ok"}`},
		{"score with decimals", `{"kind":"discovery","score":4.5,"repeats":false,"reason":"ok"}`},
		{"score as text", `{"kind":"discovery","score":"5","repeats":false,"reason":"ok"}`},
		{"kind as a number", `{"kind":3,"score":5,"repeats":false,"reason":"ok"}`},
		{"repeats as text", `{"kind":"discovery","score":5,"repeats":"false","reason":"ok"}`},
		{"reason as a number", `{"kind":"discovery","score":5,"repeats":false,"reason":7}`},
		{"empty reason", `{"kind":"discovery","score":5,"repeats":false,"reason":""}`},
		{"blank reason", `{"kind":"discovery","score":5,"repeats":false,"reason":" \n\t "}`},
		{"reason of 201 characters", `{"kind":"discovery","score":5,"repeats":false,"reason":"` + strings.Repeat("ñ", 201) + `"}`},
		{"a list", `[{"kind":"discovery","score":5,"repeats":false,"reason":"ok"}]`},
		{"a text", `"discovery"`},
		{"a number", `5`},
		{"null", `null`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			claude := answeringClaude(t, tc.answer)
			item := seedNote(t, pool, ingestedNote())

			got := process(t.Context(), pool, item)

			got.requireError(t, llm.ErrNoAnswer, llm.ErrUnavailable)
			assertUntouched(t, pool, item)
			claude.assertRuns(t, 1)
		})
	}
}

func TestCA6_AnswersAtTheLimitsAreStoredAsTheyCame(t *testing.T) {
	pool := emptyDatabase(t)
	longest := strings.Repeat("ñá", 100)
	for _, tc := range []struct {
		name           string
		said           answer
		status, reason string
	}{
		{"score 1", answer{Kind: "other", Score: 1, Reason: "Sin historia."}, "rejected", reasonLowScore},
		{"score 5", answer{Kind: "discovery", Score: 5, Reason: "Gran historia."}, "filtered", ""},
		{"reason of 200 characters", answer{Kind: "discovery", Score: 4, Reason: longest}, "filtered", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answeringClaude(t, tc.said.json(t))
			item := seedNote(t, pool, ingestedNote())
			began := databaseTime(t, pool)

			mustProcess(t, pool, item, tc.status)

			assertDecided(t, pool, item, began, itemState{
				Status: tc.status, Reason: tc.reason, Judgments: []judgment{tc.said.savedAs(tc.status)},
			})
		})
	}
}

func TestCA20_AFailedSaveLeavesNeitherStatusNorResult(t *testing.T) {
	pool := emptyDatabase(t)
	for _, write := range rejections() {
		t.Run(write.name, func(t *testing.T) {
			claude := answeringClaude(t, goodAnswer().json(t))
			item := seedNote(t, pool, ingestedNote())
			rejectWrites(t, pool, write.trigger)

			got := process(t.Context(), pool, item)

			got.requireErrorText(t, rejectedByTheTest)
			assertUntouched(t, pool, item)
			claude.assertRuns(t, 1)
		})
	}
}

func TestCA21_AnItemSentBackToIngestedIsJudgedAgain(t *testing.T) {
	pool := emptyDatabase(t)
	for _, tc := range []struct {
		name           string
		oldReason      string
		old            judgment
		said           answer
		status, reason string
	}{
		{"rejected before, now accepted", reasonLowScore, judgedAgo(2*day, 2).rejected(), goodAnswer(), "filtered", ""},
		{
			"accepted before, now rejected", "", judgedAgo(2*day, 5),
			answer{Kind: "other", Score: 3, Reason: "Poco."}, "rejected", reasonLowScore,
		},
		{"repeated before, now accepted", reasonRepeated, judgedAgo(2*day, 5).repeated(), goodAnswer(), "filtered", ""},
		{
			"accepted before, now repeated", "", judgedAgo(2*day, 5),
			answer{Kind: "discovery", Score: 4, Repeats: true, Reason: "Ya se contó."}, "rejected", reasonRepeated,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claude := answeringClaude(t, tc.said.json(t))
			sentBack := ingestedNote()
			sentBack.reason = tc.oldReason
			item := seedNote(t, pool, sentBack)
			seedJudgment(t, pool, item, tc.old)
			began := databaseTime(t, pool)

			mustProcess(t, pool, item, tc.status)

			assertDecided(t, pool, item, began, itemState{
				Status: tc.status, Reason: tc.reason, Judgments: []judgment{tc.said.savedAs(tc.status)},
			})
			claude.assertRuns(t, 1)
		})
	}
}

// seedSentBack returns an item that the filter rejected and someone returned to ingested, with its old judgment.
func seedSentBack(t *testing.T, pool *pgxpool.Pool) (int64, itemState) {
	t.Helper()
	sentBack := ingestedNote()
	sentBack.reason = reasonLowScore
	item, old := seedNote(t, pool, sentBack), judgedAgo(2*day, 2).rejected()
	seedJudgment(t, pool, item, old)
	return item, itemState{Status: "ingested", Reason: reasonLowScore, Judgments: []judgment{old}}
}

func TestCA30_AFailedSecondJudgmentKeepsTheFirst(t *testing.T) {
	pool := emptyDatabase(t)
	t.Run("claude is not available", func(t *testing.T) {
		claude := installClaude(t, notLoggedIn, printOut, exit1)
		item, before := seedSentBack(t, pool)

		process(t.Context(), pool, item).requireError(t, llm.ErrUnavailable, llm.ErrNoAnswer)

		assertState(t, pool, item, before)
		claude.assertRuns(t, 1)
	})
	t.Run("answer out of format", func(t *testing.T) {
		claude := answeringClaude(t, `{"kind":"discovery","score":6,"repeats":false,"reason":"ok"}`)
		item, before := seedSentBack(t, pool)

		process(t.Context(), pool, item).requireError(t, llm.ErrNoAnswer, llm.ErrUnavailable)

		assertState(t, pool, item, before)
		claude.assertRuns(t, 1)
	})
	for _, write := range rejections() {
		t.Run("the database rejects "+write.name, func(t *testing.T) {
			claude := answeringClaude(t, goodAnswer().json(t))
			item, before := seedSentBack(t, pool)
			rejectWrites(t, pool, write.trigger)

			process(t.Context(), pool, item).requireErrorText(t, rejectedByTheTest)

			assertState(t, pool, item, before)
			claude.assertRuns(t, 1)
		})
	}
}

func TestCA32_AReasonWithANULIsOutOfFormat(t *testing.T) {
	pool := emptyDatabase(t)
	claude := answeringClaude(t, `{"kind":"discovery","score":5,"repeats":false,"reason":"ok\u0000"}`)
	item := seedNote(t, pool, ingestedNote())

	process(t.Context(), pool, item).requireError(t, llm.ErrNoAnswer, llm.ErrUnavailable)

	assertUntouched(t, pool, item)
	claude.assertRuns(t, 1)
}
