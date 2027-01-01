package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	maxCauseCharacters = 200
	// retriesExhausted is the subtype when claude used up its own retries without meeting the schema. It comes with
	// is_error and exit 1, but the service worked.
	retriesExhausted = "error_max_structured_output_retries"
)

var errUnexpectedOutput = errors.New("output is not the expected JSON")

// envelope uses Subtype only for retriesExhausted: it says success even when claude reports an error.
type envelope struct {
	Subtype          string           `json:"subtype"`
	IsError          *bool            `json:"is_error"`
	Result           string           `json:"result"`
	StructuredOutput *json.RawMessage `json:"structured_output"`
}

// readAnswer never quotes the output, which can repeat the question, except for the cause of a reported error.
func readAnswer(output []byte, exit *os.ProcessState) (json.RawMessage, error) {
	reply, err := decodeEnvelope(output)
	if reply.Subtype == retriesExhausted {
		return nil, ErrNoAnswer
	}
	if reply.hasError() {
		return nil, fmt.Errorf("%w: claude reported an error (%s)%s", ErrUnavailable, exit, causeSuffix(reply.Result))
	}
	if !exit.Success() {
		return nil, fmt.Errorf("%w: claude ended with %s", ErrUnavailable, exit)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return reply.answer()
}

func decodeEnvelope(output []byte) (envelope, error) {
	var reply envelope
	if err := json.Unmarshal(output, &reply); err != nil || reply.IsError == nil {
		return envelope{}, errUnexpectedOutput
	}
	return reply, nil
}

func (e envelope) hasError() bool {
	return e.IsError != nil && *e.IsError
}

func (e envelope) answer() (json.RawMessage, error) {
	if e.StructuredOutput == nil {
		return nil, ErrNoAnswer
	}
	return *e.StructuredOutput, nil
}

func causeSuffix(result string) string {
	cause := []rune(strings.Join(strings.Fields(result), " "))
	if len(cause) == 0 {
		return ""
	}
	return ": " + string(cause[:min(len(cause), maxCauseCharacters)])
}
