//go:build windows

package host

import (
	"reflect"
	"testing"
)

func TestBuildWorkerArgs(t *testing.T) {
	got := BuildWorkerArgs([]string{"service", "-server", "wss://a/ws", "-password", "p"})
	want := []string{"-server", "wss://a/ws", "-password", "p", "-worker"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildWorkerArgs = %v, want %v", got, want)
	}

	got2 := BuildWorkerArgs([]string{"install", "-worker", "-fps", "60"})
	want2 := []string{"-worker", "-fps", "60"}
	if !reflect.DeepEqual(got2, want2) {
		t.Fatalf("BuildWorkerArgs(existing -worker) = %v, want %v", got2, want2)
	}
}

func TestActiveConsoleSessionIDDoesNotPanic(t *testing.T) {
	_ = ActiveConsoleSessionID()
}

func TestQuoteArgEscapesTrailingBackslashAndQuotes(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`C:\Program Files\PlumeDesk\`, `"C:\Program Files\PlumeDesk\\"`},
		{`simple`, `simple`},
		{`a"b`, `a\"b`},
		{`--flag=hello world`, `"--flag=hello world"`},
	}
	for _, tc := range cases {
		if got := quoteArg(tc.in); got != tc.want {
			t.Fatalf("quoteArg(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestWorkerCreationFlagsNoWindow(t *testing.T) {
	const createNoWindow = 0x08000000
	flags := workerCreationFlags()
	if flags&createNoWindow == 0 {
		t.Fatalf("expected CREATE_NO_WINDOW (0x08000000) in workerCreationFlags, got 0x%x", flags)
	}
}

func TestCalcWorkerRestartBackoff(t *testing.T) {
	if got := calcWorkerRestartBackoff(1).Seconds(); got != 2 {
		t.Fatalf("backoff(1) = %vs, want 2s", got)
	}
	if got := calcWorkerRestartBackoff(2).Seconds(); got != 4 {
		t.Fatalf("backoff(2) = %vs, want 4s", got)
	}
	if got := calcWorkerRestartBackoff(3).Seconds(); got != 8 {
		t.Fatalf("backoff(3) = %vs, want 8s", got)
	}
	if got := calcWorkerRestartBackoff(4).Seconds(); got != 15 {
		t.Fatalf("backoff(4) = %vs, want 15s", got)
	}
	if got := calcWorkerRestartBackoff(10).Seconds(); got != 30 {
		t.Fatalf("backoff(10) = %vs, want 30s", got)
	}
}
