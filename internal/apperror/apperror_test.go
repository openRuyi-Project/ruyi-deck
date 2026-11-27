package apperror

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestExitCode(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "nil", err: nil, want: ExitOK},
		{name: "usage", err: Usagef("bad flag"), want: ExitUsage},
		{name: "runtime", err: Runtimef("dnf failed"), want: ExitRuntime},
		{name: "plain error defaults to runtime", err: errors.New("boom"), want: ExitRuntime},
		{name: "canceled", err: Canceled(context.Canceled), want: ExitCanceled},
		{name: "wrapped context canceled", err: Runtime(fmt.Errorf("aborted: %w", context.Canceled)), want: ExitCanceled},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExitCode(tc.err); got != tc.want {
				t.Fatalf("ExitCode(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}
