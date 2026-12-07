package job

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

// RawPosting is one posting as the source returned it.
type RawPosting struct {
	ExternalID string          // the source's own ID, unique within the source
	URL        string          // where a person views or applies to it
	Payload    json.RawMessage // the source's JSON for this posting, kept as is
	ExpiresAt  *time.Time      // when the source says it stops being listed; nil if it does not say
	// ListHash, set by the sync for an Enricher, is the hash of the list entry Payload was
	// built from: stored as payload_hash, so an unchanged entry is not enriched again.
	ListHash string
}

var slugRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)

// ValidSlug accepts a platform's company identifier: letters, digits, '-' and '_', so it
// is safe in a URL host label or path segment.
func ValidSlug(token string) error {
	if !slugRE.MatchString(token) {
		return fmt.Errorf("%q is not a company identifier (letters, digits, - and _)", token)
	}
	return nil
}

var segmentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// ValidPathSegment is ValidSlug plus inner dots ("crypto.com"), for a token used only as one
// URL path segment: the leading alphanumeric rules out the "." and ".." segments. Never use it
// for a host label.
func ValidPathSegment(token string) error {
	if !segmentRE.MatchString(token) {
		return fmt.Errorf("%q is not a company identifier (letters, digits, ., - and _)", token)
	}
	return nil
}

// NormalizedJob is the source-independent job. Unknown values stay unknown: empty strings,
// "unknown" enums and nil pointers, never a guess. Go does not interpret free text (ADR 0005):
// remote hints or skills inside descriptions are the matcher's job.
type NormalizedJob struct {
	Title           string
	CompanyName     string // empty: the sync fills in the source's display name
	DescriptionHTML string
	LocationText    string
	RemotePolicy    string   // remote | hybrid | onsite | unknown
	Countries       []string // ISO 3166-1 alpha-2, upper case
	EmploymentType  string   // full_time | part_time | contract | internship | unknown
	SalaryMin       *float64
	SalaryMax       *float64
	SalaryCurrency  *string // ISO 4217, upper case
	SalaryPeriod    *string // year | month | day | hour
	PostedAt        *time.Time
}
