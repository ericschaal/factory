package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestInfraExit(t *testing.T) {
	for name, c := range map[string]struct {
		code   int
		result bool
		want   bool
	}{
		"docker failed":           {code: 125, want: true},
		"docker failed, a result": {code: 125, result: true},
		"agent crashed":           {code: 1},
		"killed":                  {code: 137},
		"ok":                      {code: 0, result: true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := InfraExit(c.code, c.result); got != c.want {
				t.Errorf("InfraExit(%d, %v) = %v", c.code, c.result, got)
			}
		})
	}
}

func TestInfraFailure(t *testing.T) {
	for name, c := range map[string]struct {
		code   int
		stderr string
		want   bool
	}{
		"docker run's own exit": {code: 125, stderr: "docker: invalid reference format", want: true},
		"daemon down":           {code: 1, stderr: "Cannot connect to the Docker daemon at unix:///x.sock. Is the docker daemon running?", want: true},
		"api down":              {code: 1, stderr: "failed to connect to the docker API at unix:///x.sock; check if the path is correct and if the daemon is running", want: true},
		"image gone":            {code: 1, stderr: "Error response from daemon: No such image: factory-x", want: true},
		"volume gone":           {code: 1, stderr: "Error: No such volume: run-x", want: true},
		"step failed":           {code: 1, stderr: "fatal: not a git repository"},
		"step timed out":        {code: 137},
		"no commits":            {code: 3},
	} {
		t.Run(name, func(t *testing.T) {
			if got := InfraFailure(c.code, c.stderr); got != c.want {
				t.Errorf("InfraFailure(%d, %q) = %v", c.code, c.stderr, got)
			}
		})
	}
}

func TestStepInfraFailure(t *testing.T) {
	for name, c := range map[string]struct {
		code    int
		answers bool
		want    bool
	}{
		"docker's own exit":             {code: 125, answers: true, want: true},
		"daemon gone":                   {code: 1, want: true},
		"step failed, imitating docker": {code: 1, answers: true},
		"step timed out":                {code: 137, answers: true},
		"build failed in a RUN":         {code: 1, answers: true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := StepInfraFailure(c.code, c.answers); got != c.want {
				t.Errorf("StepInfraFailure(%d, %v) = %v", c.code, c.answers, got)
			}
		})
	}
}

func TestInfraQuestion(t *testing.T) {
	for name, c := range map[string]struct {
		n   int
		ask bool
	}{
		"first":        {n: 1},
		"one before":   {n: MaxInfra - 1},
		"at the cap":   {n: MaxInfra, ask: true},
		"past the cap": {n: MaxInfra + 3, ask: true},
	} {
		t.Run(name, func(t *testing.T) {
			q := InfraQuestion(c.n, "exit 125")
			if (q != nil) != c.ask {
				t.Fatalf("InfraQuestion(%d) = %+v, want a question %v", c.n, q, c.ask)
			}
			if q != nil && !strings.Contains(q.Ask, "exit 125") {
				t.Errorf("the question does not say why: %s", q.Ask)
			}
		})
	}
}

func TestRetryHarvest(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"docker failed":        {err: fmt.Errorf("bundle step: %w: exit 125", ErrInfra), want: true},
		"dispatcher stopping":  {err: fmt.Errorf("fetch: %w", context.Canceled), want: true},
		"dispatcher deadline":  {err: fmt.Errorf("fetch: %w", context.DeadlineExceeded), want: true},
		"branch deleted":       {err: errors.New("bundling t-1's work: exit status 128: fatal: bad revision")},
		"bundle step exit 128": {err: errors.New("bundle step: exit status 128")},
		"failed fsck":          {err: errors.New("fetching t-1's work: fatal: fsck error in packed object")},
		"over MaxFile":         {err: errors.New("bundle step: output over 1073741824 bytes")},
		"step deadline":        {err: errors.New("bundle step: exit status 137")},
		"moved back":           {err: errors.New("branch bead/x is at cdcd…, which has nothing past abab…")},
	} {
		t.Run(name, func(t *testing.T) {
			if got := RetryHarvest(c.err); got != c.want {
				t.Errorf("RetryHarvest(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}
