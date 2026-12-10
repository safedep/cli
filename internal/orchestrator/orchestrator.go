// Package orchestrator runs the commands of SafeDep tools and of the OS as
// subprocesses. Each command is a program and an explicit argument list. No
// shell reads it, so an argument never splits or expands.
package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Command is one program run.
type Command struct {
	// Path is the program: an absolute path, or a name that PATH finds.
	Path string
	Args []string
	// Env holds KEY=VALUE pairs that replace the variables of the same name
	// in the environment of the CLI. Nil keeps the environment of the CLI.
	Env []string
	// Stdin is the input of the program. Nil gives no input.
	Stdin []byte
}

// String returns the command as one line for a message. It is not a shell
// command line.
func (c Command) String() string {
	return strings.Join(append([]string{c.Path}, c.Args...), " ")
}

// Result is the output of a command.
type Result struct {
	Stdout []byte
	Stderr []byte
}

// ExitError is returned for a program that exits with a code other than 0.
// The Result of the call still holds its output.
type ExitError struct {
	Command  string
	ExitCode int
	Stderr   string
}

func (e *ExitError) Error() string {
	msg := fmt.Sprintf("%s: exit code %d", e.Command, e.ExitCode)
	if e.Stderr != "" {
		msg += ": " + e.Stderr
	}
	return msg
}

// Runner runs one command and waits for it.
type Runner interface {
	Run(ctx context.Context, c Command) (Result, error)
}

// Exec runs commands with os/exec.
type Exec struct{}

const (
	// A tool can start a child that keeps the output pipes open after the
	// tool exits. The wait stops after this delay.
	waitDelay = 5 * time.Second
	// Each output keeps at most this many bytes.
	outputLimit = 4 << 20
)

// Run starts c.Path with c.Args and waits until it exits or ctx ends. A
// program that PATH does not find gives an error that matches
// exec.ErrNotFound.
func (Exec) Run(ctx context.Context, c Command) (Result, error) {
	//nolint:gosec // G204: the caller names the program, and no shell reads the arguments.
	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	if c.Env != nil {
		// exec keeps the last value of a name, so a pair of c.Env wins.
		cmd.Env = append(os.Environ(), c.Env...)
	}
	if c.Stdin != nil {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}
	stdout := &limitedBuffer{limit: outputLimit}
	stderr := &limitedBuffer{limit: outputLimit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	err := cmd.Run()
	res := Result{Stdout: stdout.buf.Bytes(), Stderr: stderr.buf.Bytes()}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && ctx.Err() == nil {
		return res, &ExitError{Command: c.String(), ExitCode: exitErr.ExitCode(), Stderr: strings.TrimSpace(stderr.buf.String())}
	}
	if err != nil {
		return res, fmt.Errorf("orchestrator: %s: %w", c, err)
	}
	return res, nil
}

// limitedBuffer keeps the first limit bytes and drops the rest, so a tool
// that writes without end cannot fill the memory of the CLI. It has no
// ReadFrom, so io.Copy goes through Write.
type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
