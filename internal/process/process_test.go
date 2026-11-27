package process

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestLimitedBufferCapsMemory(t *testing.T) {
	b := NewLimitedBuffer(10)
	if _, err := b.Write([]byte("012345")); err != nil {
		t.Fatalf("Write 1 failed: %v", err)
	}
	if b.Truncated() {
		t.Fatal("expected not truncated yet")
	}
	if _, err := b.Write([]byte("6789abcdef")); err != nil {
		t.Fatalf("Write 2 failed: %v", err)
	}
	if !b.Truncated() {
		t.Fatal("expected truncated=true")
	}
	if got := b.String(); got != "0123456789... (truncated)" {
		t.Fatalf("String() = %q, want %q", got, "0123456789... (truncated)")
	}
}

func TestOSRunnerCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var stdout bytes.Buffer
	err := (OSRunner{}).Run(ctx, Spec{
		Name:   "true",
		Stdout: &stdout,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run with canceled ctx error = %v, want context.Canceled", err)
	}
}

func TestOSRunnerRunsDirectBinary(t *testing.T) {
	var stdout bytes.Buffer
	err := (OSRunner{}).Run(context.Background(), Spec{
		Name:   "echo",
		Args:   []string{"hello", "world"},
		Stdout: &stdout,
	})
	if err != nil {
		t.Fatalf("Run echo failed: %v", err)
	}
	if got := strings.TrimSpace(stdout.String()); got != "hello world" {
		t.Fatalf("stdout = %q, want %q", got, "hello world")
	}
}
