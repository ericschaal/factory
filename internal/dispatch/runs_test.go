package dispatch

import (
	"errors"
	"strings"
	"testing"

	"github.com/ericschaal/factory/internal/sh"
)

func TestOneLineShowsShErrorStderr(t *testing.T) {
	cmd := "gh pr close 42 --comment " + strings.Repeat("x", 180)
	if len(cmd) <= 160 {
		t.Fatalf("cmd length %d must exceed 160", len(cmd))
	}
	err := &sh.Error{
		Cmd:    cmd,
		Code:   1,
		Stderr: "GraphQL: Pull request is already closed\n",
		Err:    errors.New("exit status 1"),
	}
	got := oneLine(err.Error(), 160)
	if !strings.HasPrefix(got, "GraphQL: Pull request is already closed") {
		t.Errorf("oneLine(err.Error(), 160) = %q, want it to start with stderr", got)
	}
}
