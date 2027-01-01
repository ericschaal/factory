package pipeline

import (
	"reflect"
	"testing"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/contract"
)

func TestChoose(t *testing.T) {
	q := func(pick string, leads ...string) *contract.Question {
		cq := &contract.Question{Proposal: "I'll do it.", Pick: pick}
		for i, l := range leads {
			cq.Options = append(cq.Options, contract.Option{Choice: string(rune('a' + i)), Lead: l})
		}
		return cq
	}
	for _, c := range []struct {
		name   string
		s      State
		choice string
		want   Choice
		ok     bool
	}{
		{"ok on a decision", State{Question: q("A", "", contract.LeadTakes)}, "ok",
			Choice{Text: "OK: I'll do it.", Step: ChoiceAnswer}, true},
		{"letter on a decision", State{Question: q("A", "", contract.LeadTakes)}, "A",
			Choice{Text: "Go with A: a.", Step: ChoiceAnswer}, true},
		{"take it over", State{Question: q("A", "", contract.LeadTakes)}, "B",
			Choice{Text: "Go with B: b.", Step: ChoiceHold}, true},
		{"act first", State{Question: q("A", "", contract.LeadActs)}, "B",
			Choice{Text: "Go with B: b.", Step: ChoiceNote}, true},
		{"ok on a pick that acts first", State{Question: q("A", contract.LeadActs, contract.LeadActs)}, "ok",
			Choice{Text: "OK: I'll do it.", Step: ChoiceNote}, true},
		{"pressed again", State{Question: q("A", "", contract.LeadActs), Answer: "Go with B: b."}, "B",
			Choice{Text: "Go with B: b.", Step: ChoiceNoted}, true},
		{"the reply after a note", State{Question: q("A", "", contract.LeadActs), Answer: "Go with B: b."}, "A",
			Choice{Text: "Go with A: a.", Step: ChoiceAnswer}, true},
		{"ok with no pick", State{Question: q("", contract.LeadActs, "")}, "ok",
			Choice{Text: "OK: I'll do it.", Step: ChoiceAnswer}, true},
		{"an option the factory carries out", State{Question: &contract.Question{Proposal: "I'll do it.", Pick: "A",
			Options: []contract.Option{{Choice: "a"}, {Choice: "b", Grant: "allow:github"}}}}, "B",
			Choice{Text: "Go with B: b.", Step: ChoiceAnswer, Grants: []string{"allow:github"}}, true},
		{"an option that grants several and moves on", State{Question: RiskQuestion([]string{"design", "security"})}, "ok",
			Choice{Text: "OK: I'll merge this reviewed change if you accept that it touches security: auth, secrets or permissions; and that it works against a product goal or restructures code without a goal that calls for it.", Step: ChoiceAnswer,
				Grants: []string{"risk:security", "risk:design"}, To: beadtype.StageMerge}, true},
		{"ok on a pick that closes", State{Question: &contract.Question{Proposal: "I'll close it.", Pick: "A",
			Options: []contract.Option{{Choice: "Close it", Then: contract.ThenClose}, {Choice: "Keep it"}}}}, "ok",
			Choice{Text: "OK: I'll close it.", Step: ChoiceClose, Why: "Close it"}, true},
		{"letter on an option that closes", State{Question: &contract.Question{Proposal: "I'll keep it.", Pick: "A",
			Options: []contract.Option{{Choice: "Keep it"}, {Choice: "Close it", Then: contract.ThenClose}}}}, "B",
			Choice{Text: "Go with B: Close it.", Step: ChoiceClose, Why: "Close it"}, true},
		{"no such option", State{Question: q("A", "", "")}, "C", Choice{}, false},
		{"no question", State{}, "ok", Choice{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := Choose(c.s, c.choice)
			if !reflect.DeepEqual(got, c.want) || ok != c.ok {
				t.Errorf("Choose(%q) = %+v, %v; want %+v, %v", c.choice, got, ok, c.want, c.ok)
			}
		})
	}
}

func TestQuestionNotices(t *testing.T) {
	stored := State{Question: &contract.Question{ID: "7"}}
	q := contract.Question{
		ID: "8", Proposal: "I'll keep it.", Ask: "Keep the endpoint?",
		Options: []contract.Option{
			{Choice: "Remove it", Consequence: "smaller API"},
			{Choice: "Keep it", Consequence: "old clients work"},
			{Choice: "Deprecate it", Consequence: "clients get a warning"},
		},
		Pick: "B", Why: "old clients still use it.",
	}
	const fallback = "It needs you, but no question was recorded. Reply with what to do."
	for _, c := range []struct {
		name      string
		got, want QuestionNotice
	}{
		{"new question", EscalationNotice(stored, &q), QuestionNotice{
			Line:    "I'll keep it. OK?",
			Buttons: []AnswerButton{{"OK", "8", "ok"}, {"Stop", "8", "stop"}, {"Tell me more", "8", "more"}},
		}},
		{"only a stored question", EscalationNotice(stored, nil), QuestionNotice{
			Line: fallback, Buttons: []AnswerButton{{"Stop", "7", "stop"}},
		}},
		{"no question yet", EscalationNotice(State{}, nil), QuestionNotice{
			Line: fallback, Buttons: []AnswerButton{{"Stop", "", "stop"}},
		}},
		{"tell me more", FullQuestion(q), QuestionNotice{
			Line: "Keep the endpoint?",
			Body: []string{
				"A) Remove it: smaller API",
				"B) Keep it: old clients work",
				"C) Deprecate it: clients get a warning",
				"Recommended: B, because old clients still use it.",
			},
			Buttons: []AnswerButton{{"A", "8", "A"}, {"B", "8", "B"}, {"C", "8", "C"}, {"Stop", "8", "stop"}},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !reflect.DeepEqual(c.got, c.want) {
				t.Errorf("got %+v, want %+v", c.got, c.want)
			}
		})
	}
}
