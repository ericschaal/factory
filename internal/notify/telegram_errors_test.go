package notify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestErrLimiter(t *testing.T) {
	type step struct {
		after time.Duration // since the previous step
		err   string
		want  []string // what reaches OnError
	}
	const decode = "error decode update 7, skipped, json: bad field"
	tests := map[string][]step{
		"first error reported": {
			{0, "error get updates, timeout", []string{"error get updates, timeout"}},
		},
		"repeats within the window suppressed": {
			{0, "error get updates, timeout", []string{"error get updates, timeout"}},
			{5 * time.Second, "error get updates, timeout", nil},
			{50 * time.Second, "error get updates, timeout", nil},
		},
		"repeat after the window reported with the count": {
			{0, "error get updates, timeout", []string{"error get updates, timeout"}},
			{5 * time.Second, "error get updates, timeout", nil},
			{5 * time.Second, "error get updates, timeout", nil},
			{time.Minute, "error get updates, timeout", []string{"error get updates, timeout (and 2 more like it in the last 1m10s)"}},
			{5 * time.Second, "error get updates, timeout", nil},
		},
		"repeat after a quiet window reported plainly": {
			{0, "error get updates, timeout", []string{"error get updates, timeout"}},
			{2 * time.Minute, "error get updates, timeout", []string{"error get updates, timeout"}},
		},
		"different error reported right away": {
			{0, "error get updates, timeout", []string{"error get updates, timeout"}},
			{5 * time.Second, "error get updates, refused", []string{"error get updates, refused"}},
		},
		"different error reported after the count held back": {
			{0, "error get updates, timeout", []string{"error get updates, timeout"}},
			{5 * time.Second, "error get updates, timeout", nil},
			{5 * time.Second, "error get updates, refused", []string{
				"error get updates, timeout (and 1 more like it in the last 10s)",
				"error get updates, refused",
			}},
			{5 * time.Second, "error get updates, refused", nil},
		},
		"decode errors never suppressed": {
			{0, decode, []string{decode}},
			{time.Second, decode, []string{decode}},
		},
	}
	for name, steps := range tests {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			l := &errLimiter{window: time.Minute, now: func() time.Time { return now }}
			for i, s := range steps {
				now = now.Add(s.after)
				var got []string
				l.report(errors.New(s.err), func(err error) { got = append(got, err.Error()) })
				if strings.Join(got, "\n") != strings.Join(s.want, "\n") {
					t.Errorf("step %d: reported %q, want %q", i, got, s.want)
				}
			}
		})
	}
}

func TestErrLimiterKeepsTheError(t *testing.T) {
	now := time.Now()
	l := &errLimiter{window: time.Minute, now: func() time.Time { return now }}
	base := errors.New("dial: refused")
	var got error
	for range 2 {
		l.report(fmt.Errorf("error get updates, %w", base), func(err error) { got = err })
	}
	now = now.Add(2 * time.Minute)
	l.report(fmt.Errorf("error get updates, %w", base), func(err error) { got = err })
	if !errors.Is(got, base) {
		t.Errorf("%v does not unwrap to the polling error", got)
	}
}

func TestScrubbedKeepsChain(t *testing.T) {
	errNotFound := errors.New("not found")
	tests := map[string]struct {
		err     error
		target  error
		wantMsg string
	}{
		"token in message": {
			err:     fmt.Errorf("post https://api/botSECRET/sendMessage: %w", context.Canceled),
			target:  context.Canceled,
			wantMsg: "post https://api/bot<token>/sendMessage: context canceled",
		},
		"no token in message": {
			err:     fmt.Errorf("getUpdates: %w", errNotFound),
			target:  errNotFound,
			wantMsg: "getUpdates: not found",
		},
		"long message": {
			err:     fmt.Errorf("SECRET %s: %w", strings.Repeat("x", maxErrLen), errNotFound),
			target:  errNotFound,
			wantMsg: "<token> " + strings.Repeat("x", maxErrLen-len("<token> ")-len(truncatedMark)) + truncatedMark,
		},
	}
	tg := &Telegram{Token: "SECRET"}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got := tg.scrubbed(tc.err)
			if got.Error() != tc.wantMsg {
				t.Errorf("Error() = %q, want %q", got.Error(), tc.wantMsg)
			}
			if strings.Contains(got.Error(), "SECRET") {
				t.Errorf("token leaked: %q", got.Error())
			}
			if !errors.Is(got, tc.target) {
				t.Errorf("errors.Is(%v, %v) = false", got, tc.target)
			}
		})
	}
}

func TestScrubbedPassesThrough(t *testing.T) {
	err := errors.New("botSECRET")
	tests := map[string]struct {
		tg  *Telegram
		err error
	}{
		"nil error":   {tg: &Telegram{Token: "SECRET"}, err: nil},
		"empty token": {tg: &Telegram{}, err: err},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := tc.tg.scrubbed(tc.err); got != tc.err { //nolint:errorlint // the same error value, not one that wraps it
				t.Errorf("scrubbed(%v) = %v, want it unchanged", tc.err, got)
			}
		})
	}
}

func TestTruncated(t *testing.T) {
	keep := maxErrLen - len(truncatedMark)
	tests := map[string]struct {
		msg, want string
	}{
		"short":        {msg: "short", want: "short"},
		"at cap":       {msg: strings.Repeat("a", maxErrLen), want: strings.Repeat("a", maxErrLen)},
		"over cap":     {msg: strings.Repeat("a", maxErrLen+1), want: strings.Repeat("a", keep) + truncatedMark},
		"mid-rune cut": {msg: strings.Repeat("a", keep-1) + "é" + strings.Repeat("a", maxErrLen), want: strings.Repeat("a", keep-1) + truncatedMark},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got := truncated(tc.msg)
			if got != tc.want {
				t.Errorf("truncated() = %q, want %q", got, tc.want)
			}
			if len(got) > maxErrLen || !utf8.ValidString(got) {
				t.Errorf("%q: %d bytes or invalid UTF-8", got, len(got))
			}
		})
	}
}

func TestWithoutUpdate(t *testing.T) {
	errDecode := errors.New("json: bad field")
	tests := map[string]struct {
		err     error
		wantMsg string
	}{
		"no id": {
			err:     fmt.Errorf("error decode update, %s, %w", `{"text":"secret"}`, errDecode),
			wantMsg: "error decode update, json: bad field",
		},
		"with id": {
			err:     fmt.Errorf("error decode update %d, skipped, %s, %w", 12, `{"text":"secret"}`, errDecode),
			wantMsg: "error decode update 12, skipped, json: bad field",
		},
		"request error": {
			err:     fmt.Errorf("error get updates, %w", errDecode),
			wantMsg: "error get updates, json: bad field",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got := withoutUpdate(tc.err)
			if got.Error() != tc.wantMsg {
				t.Errorf("Error() = %q, want %q", got.Error(), tc.wantMsg)
			}
			if !errors.Is(got, errDecode) {
				t.Errorf("errors.Is(%v, %v) = false", got, errDecode)
			}
		})
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name, header string
		want         time.Duration
	}{
		{"none", "", 0},
		{"seconds", "300", 5 * time.Minute},
		{"seconds with spaces", " 30 ", 30 * time.Second},
		{"zero", "0", 0},
		{"negative seconds", "-5", 0},
		{"negative seconds that would wrap to a positive delay", "-10000000000", 0},
		{"signed seconds", "+5", 0},
		{"longest delay in seconds", "9223372036", 9223372036 * time.Second},
		{"seconds past the longest delay", "9223372037", 0},
		{"seconds that would wrap to a small delay", "18446744073709551615", 0},
		{"seconds past 64 bits", "99999999999999999999999", 0},
		{"date ahead", now.Add(10 * time.Minute).Format(http.TimeFormat), 10 * time.Minute},
		{"date behind", now.Add(-time.Minute).Format(http.TimeFormat), 0},
		{"not a delay", "soon", 0},
		{"fraction", "1.5", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := retryAfter(tt.header, now); got != tt.want {
				t.Errorf("retryAfter(%q) = %s, want %s", tt.header, got, tt.want)
			}
		})
	}
}
