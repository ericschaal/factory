package notify

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-telegram/bot"
)

// errRepeatWindow is how long an error repeated by the polling loop stays
// quiet: during an outage the library retries every few seconds and reports
// each failure.
const errRepeatWindow = time.Minute

// errLimiter passes an error on at once, then holds back the same message
// for its window and passes on the next one after it with the count it held
// back. A different message passes at once, after the count held back of
// the one before; so does an undecodable update, as each is a lost update.
type errLimiter struct {
	window time.Duration
	now    func() time.Time

	mu         sync.Mutex
	last       error
	since      time.Time // when last was passed on
	suppressed int
}

func (l *errLimiter) report(err error, out func(error)) {
	if strings.HasPrefix(err.Error(), decodeUpdatePrefix) {
		out(err)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	same := l.last != nil && err.Error() == l.last.Error()
	if same && now.Sub(l.since) < l.window {
		l.suppressed++
		return
	}
	reported := err
	if l.suppressed > 0 {
		held := fmt.Errorf("%w (and %d more like it in the last %s)", l.last, l.suppressed, now.Sub(l.since).Round(time.Second))
		if same {
			reported = held
		} else {
			out(held)
		}
	}
	l.last, l.since, l.suppressed = err, now, 0
	out(reported)
}

// maxErrLen caps the length of an error message leaving the package: the
// library copies a whole non-JSON response body, such as a proxy's HTML
// error page, into its error.
const maxErrLen = 300

// truncatedMark ends a message cut to maxErrLen.
const truncatedMark = "… (truncated)"

// scrubbed keeps the token out of error messages and logs, and cuts the
// message to maxErrLen.
func (t *Telegram) scrubbed(err error) error {
	if err == nil {
		return nil
	}
	orig := err.Error()
	msg := orig
	if t.Token != "" {
		msg = strings.ReplaceAll(msg, t.Token, "<token>")
	}
	msg = truncated(msg)
	if msg == orig {
		return err
	}
	return &scrubbedErr{msg: msg, err: err}
}

// truncated cuts msg on a rune boundary so that, with truncatedMark, it
// fits in maxErrLen bytes.
func truncated(msg string) string {
	if len(msg) <= maxErrLen {
		return msg
	}
	n := maxErrLen - len(truncatedMark)
	for n > 0 && !utf8.RuneStart(msg[n]) {
		n--
	}
	return msg[:n] + truncatedMark
}

// decodeUpdatePrefix starts the errors go-telegram/bot's getUpdates reports
// for an update it cannot decode: "error decode update, <raw>, <err>" or
// "error decode update <id>, skipped, <raw>, <err>". It is tied to that
// wording; TestUpdateNotInOnError fails if an upgrade changes it.
const decodeUpdatePrefix = "error decode update"

// withoutUpdate drops the raw update from a decode error: updates come from
// any chat the bot is in, so their text and senders stay out of the logs.
// The message keeps the update id and the decode error, which names only
// the field and type, and the error still unwraps to the original.
func withoutUpdate(err error) error {
	msg := err.Error()
	decodeErr := errors.Unwrap(err)
	if !strings.HasPrefix(msg, decodeUpdatePrefix) || decodeErr == nil {
		return err
	}
	head := decodeUpdatePrefix
	var id int64
	if _, e := fmt.Sscanf(msg, decodeUpdatePrefix+" %d, skipped,", &id); e == nil {
		head = fmt.Sprintf("%s %d, skipped", decodeUpdatePrefix, id)
	}
	return &scrubbedErr{msg: head + ", " + decodeErr.Error(), err: err}
}

// scrubbedErr shows a message without the token or a raw update, or cut
// short, but still unwraps to the original error, so errors.Is and errors.As
// reach it.
type scrubbedErr struct {
	msg string
	err error
}

func (e *scrubbedErr) Error() string { return e.msg }
func (e *scrubbedErr) Unwrap() error { return e.err }

// recordingClient keeps how one call's HTTP exchange ended. The library
// gives a typed error for a rate limit only: a server error, or a proxy's
// error page, reaches its caller as text, so the status is read here.
type recordingClient struct {
	client bot.HttpClient

	mu         sync.Mutex
	status     int           // of the last response; 0 for none
	retryAfter time.Duration // its Retry-After; 0 for none
	transport  error         // why the last request got no response
}

func (c *recordingClient) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.client.Do(req)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status, c.retryAfter, c.transport = 0, 0, err
	if err == nil {
		c.status = resp.StatusCode
		c.retryAfter = retryAfter(resp.Header.Get("Retry-After"), time.Now())
	}
	return resp, err
}

// retryAfter reads a Retry-After header, a count of seconds or an HTTP
// date, as the wait it asks for at now; 0 when it asks for none, cannot be
// read or does not fit a time.Duration.
func retryAfter(header string, now time.Time) time.Duration {
	header = strings.TrimSpace(header)
	if secs, err := strconv.ParseUint(header, 10, 64); err == nil {
		return seconds(secs)
	}
	if at, err := http.ParseTime(header); err == nil {
		return max(at.Sub(now), 0)
	}
	return 0
}

// seconds is n seconds as a time.Duration; 0 when they do not fit one.
func seconds(n uint64) time.Duration {
	if n > uint64(math.MaxInt64/time.Second) {
		return 0
	}
	return time.Duration(n) * time.Second
}

// classified returns shown, the error to report for the call's failure
// cause, as a RetryableError when the call may work later: the request got
// no response while ctx was still live, or Telegram or a proxy before it
// answered with a rate limit or a server error. Its delay is the longer of
// what Telegram's answer and the Retry-After header ask. Anything else is a
// rejection that a retry would meet again.
func (c *recordingClient) classified(ctx context.Context, cause, shown error) error {
	c.mu.Lock()
	status, after, transport := c.status, c.retryAfter, c.transport
	c.mu.Unlock()
	var limited *bot.TooManyRequestsError
	switch {
	case transport != nil:
		if ctx.Err() != nil {
			return shown
		}
		return &RetryableError{Err: shown}
	case errors.As(cause, &limited):
		// A negative retry_after asks for no wait.
		return &RetryableError{Err: shown, After: max(after, seconds(uint64(max(limited.RetryAfter, 0))))}
	case status == http.StatusTooManyRequests, status >= http.StatusInternalServerError:
		return &RetryableError{Err: shown, After: after}
	}
	return shown
}
