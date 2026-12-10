package main

import (
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/dispatch"
)

// testRepo gives r the config c and the facts of a default branch main.
func testRepo(r *dispatch.Repo, c *config.Repo) *dispatch.Repo {
	r.SetConfig(c)
	r.SetFacts(dispatch.Facts{Branch: "main"})
	return r
}
