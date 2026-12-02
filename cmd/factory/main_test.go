package main

import (
	"context"
	"strings"
	"testing"
)

func TestParseFreeText(t *testing.T) {
	tests := []struct {
		args []string
		want func(c cli) bool
	}{
		{[]string{"answer", "x", "- use option A"}, func(c cli) bool { return c.Answer.ID == "x" && c.Answer.Text == "- use option A" }},
		{[]string{"answer", "x", "--cap is 3"}, func(c cli) bool { return c.Answer.Text == "--cap is 3" }},
		{[]string{"answer", "x", "--", "plain"}, func(c cli) bool { return c.Answer.Text == "plain" }},
		{[]string{"plan", "fix", "the", "--cap", "parsing"}, func(c cli) bool {
			return len(c.Plan.Goal) == 4 && c.Plan.Goal[2] == "--cap"
		}},
		{[]string{"cap", "3"}, func(c cli) bool { return c.Cap.N == 3 }},
	}
	for _, tt := range tests {
		var c cli
		if _, err := parse(newParser(&c, context.Background()), tt.args); err != nil {
			t.Errorf("%q: %v", tt.args, err)
		} else if !tt.want(c) {
			t.Errorf("%q: parsed to %+v", tt.args, c)
		}
	}
}

func TestPlanPromptAlwaysStartsTheSkill(t *testing.T) {
	if got := planPrompt(""); got != "/factory:plan-beads" {
		t.Errorf("no goal: %q", got)
	}
	if got := planPrompt("clean the tests"); got != "/factory:plan-beads plan clean the tests" {
		t.Errorf("goal: %q", got)
	}
}

func TestLogRejectsNegativeN(t *testing.T) {
	err := (logCmd{N: -1}).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "-n") {
		t.Fatalf("logCmd{N: -1}.Run = %v, want an error naming -n", err)
	}
}
