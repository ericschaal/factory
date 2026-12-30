package agent

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
)

// claudeEntry is a line of a Claude Code transcript. The API's errors are
// assistant entries too, with no usage.
type claudeEntry struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Message   *struct {
		assistantMessage
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	IsAPIError   bool   `json:"isApiErrorMessage"`
	APIErrorType string `json:"apiErrorType"`
	Params       struct {
		RateLimitInfo *claudeLimit `json:"rate_limit_info"`
	} `json:"apiErrorParams"`
}

// limit is the usage limit the API error e says, nil for another error.
func (e *claudeEntry) limit() *agentrun.LimitError {
	var blocks []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(e.Message.Content, &blocks)
	var text []string
	for _, b := range blocks {
		text = append(text, b.Text)
	}
	line := strings.Join(text, "\n")
	l := claudeLog{rateLimit: e.Params.RateLimitInfo}
	// A reset time in the text is in the container's zone, taken to be the
	// timestamp's: UTC, unless a recipe's image sets another.
	return l.limit(&resultLine{Result: line, APIErrorType: e.APIErrorType}, []string{line}, e.Timestamp)
}

func (*Claude) ReadSession(transcripts ...string) (agentrun.Result, error) {
	var r agentrun.Result
	var last lastAnswer
	messages := map[string]assistantMessage{}
	err := readTranscripts(transcripts, func(line []byte) {
		var e claudeEntry
		if json.Unmarshal(line, &e) != nil || e.Type != "assistant" || e.Message == nil {
			return
		}
		if e.IsAPIError {
			if limit := e.limit(); limit != nil {
				last.add(e.Timestamp, limit)
			}
			return
		}
		if m := e.Message.assistantMessage; m.ID != "" {
			messages[m.ID] = m
			if m.tokens().Tokens() > 0 {
				last.add(e.Timestamp, nil)
			}
		}
	})
	for _, m := range messages {
		u := m.tokens()
		if u.Tokens() > 0 {
			u.NoPrice = true
			r.Record(m.Model, u)
		}
	}
	r.Err = last.err()
	return r, err
}
