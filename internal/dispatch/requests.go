package dispatch

import (
	"context"
	"slices"
	"time"

	"github.com/ericschaal/factory/internal/config"
)

// requestKind is one kind of round the lead can ask for by hand. A request
// is the repo's control key in the kind's own list of the control file.
type requestKind struct {
	list func(*config.Control) *[]string
	// noun and command name the kind in the log line of a failed restore.
	noun, command string
}

var (
	auditRequests = requestKind{
		list:    func(c *config.Control) *[]string { return &c.Audit },
		noun:    "audit",
		command: "factory audit",
	}
	refineRequests = requestKind{
		list:    func(c *config.Control) *[]string { return &c.Refine },
		noun:    "refinement",
		command: "factory refine",
	}
)

// add asks for a round in r, once however often it is called.
func (k requestKind) add(c *config.Control, r *Repo) {
	list, key := k.list(c), controlKey(r)
	if !slices.Contains(*list, key) {
		*list = append(*list, key)
	}
}

// clear uses up the request for r. It stops waiting for the control lock
// when ctx ends, and the request then stays saved.
func (k requestKind) clear(ctx context.Context, ctrl config.ControlFile, r *Repo) error {
	_, err := ctrl.UpdateContext(ctx, func(c *config.Control) {
		list, key := k.list(c), controlKey(r)
		*list = slices.DeleteFunc(*list, func(s string) bool { return s == key })
	})
	return err
}

// restoreRequest puts back the request a round cleared and then could not
// record its start for, so the lead's request is tried again instead of
// lost. It outlives ctx: a dispatcher that is stopping still keeps the
// request.
func (d *Dispatcher) restoreRequest(ctx context.Context, k requestKind, r *Repo) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if _, err := d.Control.UpdateContext(ctx, func(c *config.Control) { k.add(c, r) }); err != nil {
		d.logf("%s: restore the forced %s request: %v; ask again with %s", r.Name, k.noun, err, k.command)
	}
}
