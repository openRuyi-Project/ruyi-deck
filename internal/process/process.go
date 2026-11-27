// Package process executes external commands with explicit arguments,
// context cancellation support, and bounded error diagnostic capture.
package process

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// DefaultDiagnosticLimit bounds captured stderr bytes when diagnosing failed commands.
const DefaultDiagnosticLimit = 16 * 1024

// Spec describes an external program invocation using explicit arguments (never a shell).
type Spec struct {
	Name   string
	Args   []string
	Dir    string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Runner abstracts external binary discovery and execution for unit testing.
type Runner interface {
	LookPath(file string) (string, error)
	Run(ctx context.Context, spec Spec) error
}

// OSRunner executes commands on the host operating system via os/exec.
type OSRunner struct{}

// LookPath checks whether an executable exists on PATH.
func (OSRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

// Run invokes spec.Name with spec.Args using exec.CommandContext.
func (OSRunner) Run(ctx context.Context, spec Spec) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}

	cmd := exec.CommandContext(ctx, spec.Name, spec.Args...)
	cmd.Dir = spec.Dir
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout

	diag := NewLimitedBuffer(DefaultDiagnosticLimit)
	if spec.Stderr != nil {
		cmd.Stderr = io.MultiWriter(spec.Stderr, diag)
	} else {
		cmd.Stderr = diag
	}

	err := cmd.Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("command %s interrupted: %w", spec.Name, ctx.Err())
	}
	detail := strings.TrimSpace(diag.String())
	if detail != "" {
		return fmt.Errorf("command %s failed: %w: %s", spec.Name, err, detail)
	}
	return fmt.Errorf("command %s failed: %w", spec.Name, err)
}

// LimitedBuffer retains up to limit bytes written to it and discards any overflow,
// recording whether truncation occurred.
type LimitedBuffer struct {
	limit     int
	buf       bytes.Buffer
	truncated bool
}

// NewLimitedBuffer creates a LimitedBuffer with the given byte cap.
func NewLimitedBuffer(limit int) *LimitedBuffer {
	if limit <= 0 {
		limit = DefaultDiagnosticLimit
	}
	return &LimitedBuffer{limit: limit}
}

// Write appends up to the remaining byte budget and silently discards excess bytes.
func (b *LimitedBuffer) Write(p []byte) (int, error) {
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:rem])
			b.truncated = true
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

// String returns the captured text, appending a truncation note if capped.
func (b *LimitedBuffer) String() string {
	s := b.buf.String()
	if b.truncated {
		return s + "... (truncated)"
	}
	return s
}

// Truncated reports whether any written bytes were discarded.
func (b *LimitedBuffer) Truncated() bool {
	return b.truncated
}
