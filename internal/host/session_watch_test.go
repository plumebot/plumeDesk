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
