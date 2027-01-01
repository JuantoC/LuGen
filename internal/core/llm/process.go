package llm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	maxOutputBytes = 1024 * 1024
	// heldOutputWait is how long to wait for the output once claude ended, in case a child holds it open.
	heldOutputWait = time.Second
)

var errOutputTooLong = fmt.Errorf("output exceeds the limit of %d bytes", maxOutputBytes)

// runClaude fails only if claude could not run to its end; the exit status is for the caller to judge.
func runClaude(ctx context.Context, dir string, q Question) ([]byte, *os.ProcessState, error) {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	output := &cappedOutput{stop: stop}
	//nolint:gosec // G204: fixed program without a shell; the untrusted text goes through stdin
	cmd := exec.CommandContext(ctx, "claude",
		"-p", "--safe-mode", "--setting-sources=", "--strict-mcp-config", "--tools", "", "--no-session-persistence",
		"--effort", "low", "--model", q.Model, "--system-prompt", q.Instructions,
		"--json-schema", string(q.Schema), "--output-format", "json")
	cmd.Dir = dir
	cmd.Env = allowedEnv()
	cmd.Stdin = bytes.NewReader(withoutMentions(q.Data))
	cmd.Stdout = output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd.Process) }
	cmd.WaitDelay = heldOutputWait

	err := cmd.Run()
	if cmd.Process != nil {
		// Usually no child is left to kill; one that is could keep writing in dir while it is removed.
		_ = killGroup(cmd.Process)
	}
	return output.content, cmd.ProcessState, runFailure(ctx, err)
}

// withoutMentions escapes each @ of a valid JSON document: claude opens the file that follows a literal one.
func withoutMentions(document []byte) []byte {
	return bytes.ReplaceAll(document, []byte("@"), []byte(`\u0040`))
}

// runFailure accepts exec.ErrWaitDelay: claude ended well and only a child held its output open.
func runFailure(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	if ctx.Err() != nil {
		return interruption(ctx)
	}
	if _, exited := errors.AsType[*exec.ExitError](err); exited {
		return nil
	}
	return fmt.Errorf("%w: run claude: %w", ErrUnavailable, withoutPath(err))
}

// allowedEnv is never nil: a nil Env would pass the whole environment, with the database password.
func allowedEnv() []string {
	env := []string{"CLAUDE_CODE_DISABLE_ATTACHMENTS=1"}
	for _, name := range []string{"PATH", "HOME", "CLAUDE_CONFIG_DIR", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
		if value, defined := os.LookupEnv(name); defined {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func killGroup(leader *os.Process) error {
	if err := syscall.Kill(-leader.Pid, syscall.SIGKILL); err != nil {
		return fmt.Errorf("kill the process group of claude: %w", err)
	}
	return nil
}

func interruption(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, errOutputTooLong) {
		return fmt.Errorf("%w: %w", ErrUnavailable, cause)
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return fmt.Errorf("ask claude: %w", ctx.Err())
	}
	return fmt.Errorf("%w: question timed out: %w", ErrUnavailable, ctx.Err())
}

// cappedOutput stops claude as soon as its output passes maxOutputBytes.
type cappedOutput struct {
	content []byte
	stop    context.CancelCauseFunc
}

func (o *cappedOutput) Write(chunk []byte) (int, error) {
	if len(o.content)+len(chunk) > maxOutputBytes {
		o.stop(errOutputTooLong)
		return 0, errOutputTooLong
	}
	o.content = append(o.content, chunk...)
	return len(chunk), nil
}
