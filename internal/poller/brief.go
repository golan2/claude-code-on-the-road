package poller

import (
	"fmt"
	"strings"
)

// maxBriefWords is the hard cap on PC's "brief" field. A brief over this
// length is trimmed down to its first maxBriefWords words rather than
// rejected — see trimBrief.
const maxBriefWords = 7

// trimBrief enforces maxBriefWords on brief, keeping only its first
// maxBriefWords whitespace-separated words. A brief already within the cap
// is returned unchanged.
func trimBrief(brief string) string {
	words := strings.Fields(brief)
	if len(words) <= maxBriefWords {
		return brief
	}
	return strings.Join(words[:maxBriefWords], " ")
}

// briefSuffix formats the optional "brief" field PC may set on any request
// as a trailing clause for the existing pickup/response log line — so every
// request produces exactly one log line, never a second one just for the
// brief. It also enforces maxBriefWords, trimming an over-length brief
// before it reaches the log. A missing brief doesn't fail the request; it's
// folded into that same line as an inline warning instead of a separate line.
func briefSuffix(brief string) string {
	if brief == "" {
		return " - WARNING: no brief provided"
	}
	return fmt.Sprintf(" - brief: %q", trimBrief(brief))
}
