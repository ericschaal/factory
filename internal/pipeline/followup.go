package pipeline

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/ericschaal/factory/internal/beads/beadtype"
	"github.com/ericschaal/factory/internal/runrec"
)

// followupMetadata is the metadata key that marks a filed follow-up with its
// followupKey. Beads already filed carry both, so changing either files their
// follow-ups again.
const followupMetadata = "factory.followup"

func followupKey(source, title string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(source+"\x00"+title)))
}

// FoundSpec is what bd files for a bead found to file off bead source,
// marked so FiledFollowups recognizes it later.
func FoundSpec(source string, b runrec.Bead) beadtype.Spec {
	key := followupKey(source, b.Title)
	sp := beadtype.Spec{Source: beadtype.FollowUp, Title: b.Title, Type: b.Type, Priority: b.Priority, Description: b.Description,
		Metadata: map[string]json.RawMessage{followupMetadata: json.RawMessage(strconv.Quote(key))}}
	if b.DiscoveredFrom != "" {
		sp.Deps = []string{beadtype.DiscoveredFrom(b.DiscoveredFrom)}
	}
	return sp
}

// FiledFollowups are the follow-ups that need no filing.
type FiledFollowups struct {
	openTitles map[string]bool
	keys       map[string]bool
}

// NewFiledFollowups recognizes the follow-ups already filed among all, the
// repo's beads in every status. A marked bead is known by its marker alone,
// since its title may have changed; the link to its source identifies an
// older, unmarked one.
func NewFiledFollowups(all []beadtype.Bead) FiledFollowups {
	f := FiledFollowups{openTitles: map[string]bool{}, keys: map[string]bool{}}
	for _, b := range all {
		if b.Status != beadtype.StatusClosed {
			f.openTitles[b.Title] = true
		}
		if key := b.MetadataString(followupMetadata); key != "" {
			f.keys[key] = true
			continue
		}
		for _, dep := range b.Dependencies {
			if dep.Type == "discovered-from" {
				f.Add(dep.DependsOn, b.Title)
			}
		}
	}
	return f
}

// Has reports whether the follow-up of bead source titled title is already
// filed. An open bead with that title counts whatever its source.
func (f FiledFollowups) Has(source, title string) bool {
	return f.openTitles[title] || f.keys[followupKey(source, title)]
}

// Add records that the follow-up of bead source titled title is filed.
func (f FiledFollowups) Add(source, title string) {
	f.keys[followupKey(source, title)] = true
}
