package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agentrun"
	"github.com/ericschaal/factory/internal/sh"
)

// Query is a single prompt with no session to resume, workspace to mount
// or extra tools to grant.
type Query struct {
	// Meter receives the parsed counters even when the answer is unusable.
	Meter              *agentrun.Result
	Dir, Model, Effort string
	Prompt             string
	JSONSchema         string // empty asks for plain text
}

func (q Query) spec() Spec {
	return Spec{Dir: q.Dir, Model: q.Model, Effort: q.Effort, Prompt: q.Prompt,
		JSONSchema: q.JSONSchema, Confined: true, ephemeral: true}
}

// run keeps the command error and the provider's diagnosis together.
// Even an exit code of zero can mean the final answer never arrived.
func (q Query) run(ctx context.Context, cmd *exec.Cmd, name string, parse func(io.Reader, *agentrun.Result)) (string, error) {
	cmd.Dir = q.Dir
	out, err := cmd.CombinedOutput()
	var r agentrun.Result
	parse(bytes.NewReader(out), &r)
	if q.Meter != nil {
		*q.Meter = agentrun.Result{Usage: r.Usage, ByModel: r.ByModel, Model: r.Model}
	}
	if err != nil || r.Err != nil || r.IsError {
		err = errors.Join(ctx.Err(), err, r.Err)
		switch {
		case err == nil && r.Text != "":
			err = errors.New(r.Text)
		case err == nil:
			err = errors.New("provider rejected the prompt")
		case r.Text != "" && r.Err == nil:
			err = fmt.Errorf("%w: %s", err, r.Text)
		}
		return "", &sh.Error{Cmd: name, Err: err, Stderr: string(out)}
	}
	if q.JSONSchema != "" {
		if r.Structured == nil {
			return "", fmt.Errorf("%s: no structured output: %s", name, r.Text)
		}
		return string(r.Structured), nil
	}
	if text := strings.TrimSpace(r.Text); text != "" {
		return text, nil
	}
	return "", &sh.Error{Cmd: name, Err: errors.New("no final response"), Stderr: string(out)}
}

// probe asks only providers without a cheaper quota endpoint.
func probe(ctx context.Context, b Backend, spec Spec, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "factory-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	_, err = b.Ask(ctx, Query{Dir: dir, Model: spec.Model, Meter: spec.Meter, Prompt: "Reply with OK."})
	return err
}
