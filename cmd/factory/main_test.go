package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
)

const testMainEnv = "FACTORY_TEST_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(testMainEnv) != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestParseFreeText(t *testing.T) {
	tests := []struct {
		args []string
		want func(c cli) bool
	}{
		{[]string{"answer", "x", "- use option A"}, func(c cli) bool { return c.Answer.ID == "x" && c.Answer.Text == "- use option A" }},
		{[]string{"answer", "x", "--cap is 3"}, func(c cli) bool { return c.Answer.Text == "--cap is 3" }},
		{[]string{"answer", "x", "--", "plain"}, func(c cli) bool { return c.Answer.Text == "plain" }},
		{[]string{"answer", "x", "--", "--help"}, func(c cli) bool { return c.Answer.Text == "--help" }},
		{[]string{"answer", "x", "--help is not what I need"}, func(c cli) bool {
			return c.Answer.Text == "--help is not what I need"
		}},
		{[]string{"plan", "--model", "claude:m@high", "add", "an", "export", "button"}, func(c cli) bool {
			return c.Plan.Model != nil && *c.Plan.Model == "claude:m@high" && strings.Join(c.Plan.Goal, " ") == "add an export button"
		}},
		{[]string{"plan", "explain", "--model", "selection"}, func(c cli) bool {
			return c.Plan.Model == nil && strings.Join(c.Plan.Goal, " ") == "explain --model selection"
		}},
		{[]string{"plan", "fix", "the", "--cap", "parsing"}, func(c cli) bool {
			return len(c.Plan.Goal) == 4 && c.Plan.Goal[2] == "--cap"
		}},
		{[]string{"hook", "pretool"}, func(cli) bool { return true }},
		{[]string{"drop", "x"}, func(c cli) bool { return c.Drop.ID == "x" }},
		{[]string{"doctor", "--colima-yaml"}, func(c cli) bool { return c.Doctor.ColimaYAML }},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			var c cli
			if _, err := parse(newParser(context.Background(), &c), tt.args); err != nil {
				t.Errorf("%q: %v", tt.args, err)
			} else if !tt.want(c) {
				t.Errorf("%q: parsed to %+v", tt.args, c)
			}
		})
	}
	for _, flag := range []string{"--help", "-h"} {
		args := []string{"answer", "x", flag}
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var c cli
			var out strings.Builder
			type exited struct{ code int }
			k := newParser(context.Background(), &c,
				kong.Writers(&out, &out),
				kong.Exit(func(code int) { panic(exited{code}) }))
			defer func() {
				e, ok := recover().(exited)
				if !ok || e.code != 0 {
					t.Errorf("%q: want help and exit 0, got %+v", args, e)
				}
				if c.Answer.Text != "" {
					t.Errorf("%q: answer text set to %q", args, c.Answer.Text)
				}
				if !strings.Contains(out.String(), "factory answer") {
					t.Errorf("%q: printed %q, want answer's usage", args, out.String())
				}
			}()
			_, _ = parse(k, args)
		})
	}
}

func TestUsageErrorExits2OnStderr(t *testing.T) {
	tests := map[string][]string{
		"missing argument": {"cap"},
		"unknown flag":     {"status", "--nope"},
		"unknown command":  {"nope"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			var c cli
			var stdout, stderr strings.Builder
			type exited struct{ code int }
			k := newParser(context.Background(), &c,
				kong.Writers(&stdout, &stderr),
				kong.Exit(func(code int) { panic(exited{code}) }))
			defer func() {
				if e, ok := recover().(exited); !ok || e.code != 2 {
					t.Errorf("%q: want exit 2, got %+v", args, e)
				}
				if stdout.Len() != 0 {
					t.Errorf("%q: stdout %q, want nothing", args, stdout.String())
				}
				if got := stderr.String(); !strings.Contains(got, "Usage: factory") || !strings.Contains(got, "factory: error:") {
					t.Errorf("%q: stderr %q, want the usage and the error", args, got)
				}
			}()
			_, err := parse(k, args)
			exitOnParseError(k, err)
		})
	}
}
