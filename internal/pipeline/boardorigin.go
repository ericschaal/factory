package pipeline

import (
	"regexp"
	"strings"

	"github.com/ericschaal/factory/internal/beads/beadtype"
)

const pullRequestURL = `https?://[A-Za-z0-9.-]+(?::[0-9]+)?/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+`

var (
	flakyOriginPR     = regexp.MustCompile(`^CI check "(?:[^"\\]|\\.)*" failed on (` + pullRequestURL + `) at `)
	originPR          = regexp.MustCompile(`^` + pullRequestURL + `$`)
	describedOriginPR = regexp.MustCompile(`(?m)^(?:Escaped from |Follow-up from (?:the review of )?)(` + pullRequestURL + `|(?:PR )?#[0-9]+)(?:[ :.,)]|$)`)
)

const (
	prFromDescription = "description"
	prFromOrigin      = "origin"
)

func (v *BoardBead) setSource(b *beadtype.Bead) {
	source := SourceOf(b)
	for _, entry := range beadtype.Sources {
		if entry.Name == string(source) {
			v.Source, v.SourceMeans = entry.Tag, entry.Means
			break
		}
	}
	if id := OriginID(b); id != "" {
		v.From = &Ref{ID: id}
	}
	if source == beadtype.FollowUp {
		if match := describedOriginPR.FindStringSubmatch(b.Description); match != nil {
			v.FromPR = strings.TrimPrefix(match[1], "PR ")
		} else if match := flakyOriginPR.FindStringSubmatch(b.Description); match != nil {
			v.FromPR = match[1]
		}
		if v.FromPR != "" {
			v.FromPRSource = prFromDescription
			if strings.HasPrefix(v.FromPR, "#") {
				v.FromPRNumber = v.FromPR
			}
		}
	}
}

// OriginID returns the bead from which b was discovered.
func OriginID(b *beadtype.Bead) string {
	for _, dep := range b.Dependencies {
		if dep.Type == "discovered-from" && dep.DependsOn != "" {
			return dep.DependsOn
		}
	}
	return ""
}

func (v *BoardBead) SetOrigin(b *beadtype.Bead) {
	s, _, err := LoadState(b)
	v.setOrigin(&Ref{ID: b.ID, Title: b.Title}, s.PR, err == nil)
}

func (v *BoardBead) SetOriginFromBoard(seen BoardBead) {
	pr := ""
	if seen.FromPRSource == prFromOrigin {
		pr = seen.FromPR
	}
	v.setOrigin(seen.From, pr, seen.FromOriginRead)
}

func (v *BoardBead) setOrigin(origin *Ref, pr string, read bool) {
	if v.From == nil || origin == nil || v.From.ID != origin.ID {
		return
	}
	v.From = origin
	v.FromOriginRead = read
	if v.FromPRSource == prFromDescription && v.FromPRNumber == "" {
		return
	}
	v.FromPR = v.FromPRNumber
	v.FromPRSource = ""
	if v.FromPRNumber != "" {
		v.FromPRSource = prFromDescription
	}
	if read && originPR.MatchString(pr) &&
		(v.FromPRNumber == "" || strings.HasSuffix(pr, "/"+v.FromPRNumber[1:])) {
		v.FromPR = pr
		v.FromPRSource = prFromOrigin
	}
}
