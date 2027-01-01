// Package llm asks Claude questions through the claude CLI.
package llm

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const defaultTimeout = 60 * time.Second

var (
	// ErrUnavailable is a failure of the system: the question is not to blame.
	ErrUnavailable = errors.New("claude is unavailable")
	// ErrNoAnswer is a failure of this question: claude worked and gave no structured output.
	ErrNoAnswer = errors.New("claude gave no structured answer")

	errInvalidData = errors.New("question data is not valid JSON")
)

// Question carries untrusted content only in Data, a JSON document.
type Question struct {
	Model        string
	Instructions string
	Data         json.RawMessage
	Schema       json.RawMessage
}

// Client limits each question to Timeout; zero means defaultTimeout.
type Client struct {
	Timeout time.Duration
}

// Ask returns the structured output without validating it against the schema.
func (c Client) Ask(ctx context.Context, q Question) (json.RawMessage, error) {
	if !json.Valid(q.Data) {
		return nil, errInvalidData
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(c.Timeout, defaultTimeout))
	defer cancel()
	dir, err := os.MkdirTemp("", "lugen-claude-")
	if err != nil {
		return nil, fmt.Errorf("%w: create a temporary folder: %w", ErrUnavailable, withoutPath(err))
	}
	answer, err := askIn(ctx, dir, q)
	if removeErr := os.RemoveAll(dir); removeErr != nil {
		return nil, joinRemoveError(err, fmt.Errorf("%w: remove the temporary folder %s: %w",
			ErrUnavailable, filepath.Base(dir), withoutPath(removeErr)))
	}
	return answer, err
}

// withoutPath drops the path, which repeats values of the environment such as PATH or TMPDIR.
func withoutPath(err error) error {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return pathErr.Err
	}
	return err
}

// joinRemoveError drops ErrNoAnswer, which never goes along with ErrUnavailable.
func joinRemoveError(err, removeErr error) error {
	if err == nil || errors.Is(err, ErrNoAnswer) {
		return removeErr
	}
	return fmt.Errorf("%w; %w", err, removeErr)
}

func askIn(ctx context.Context, dir string, q Question) (json.RawMessage, error) {
	output, exit, err := runClaude(ctx, dir, q)
	if err != nil {
		return nil, err
	}
	return readAnswer(output, exit)
}
