// Package ingest fetches job postings from sources and stores them as canonical jobs
// (ADR 0005). Each source kind is an Adapter in its own subpackage.
package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/NobodyOne04/jobradar/internal/domain/job"
	"github.com/NobodyOne04/jobradar/internal/store"
)

// RawPosting and NormalizedJob live in domain/job (ADR 0016); the aliases keep the adapters
// compiling until they move (ADR-0016.5).
type (
	// RawPosting is one posting as the source returned it.
	RawPosting = job.RawPosting
	// NormalizedJob is the source-independent job.
	NormalizedJob = job.NormalizedJob
)

// ErrTruncated is returned by Fetch, together with the postings it did get, when the source
// has more than the adapter will fetch. The sync stores what it got but closes nothing as
// "missing", because the rest may still be listed.
var ErrTruncated = errors.New("listing truncated")

// ConfigValidator is implemented by adapters whose sources take settings in config. The API
// calls it when a source is created, so a bad config fails then, not at every sync.
type ConfigValidator interface {
	ValidateConfig(config json.RawMessage) error
}

// BoardTokenValidator is implemented by adapters that put board_token into a URL's host or
// path. The API calls it when a source is created; Fetch calls it too (ADR 0014).
type BoardTokenValidator interface {
	ValidateBoardToken(token string) error
}

// ValidSlug accepts a platform's company identifier; see job.ValidSlug.
func ValidSlug(token string) error { return job.ValidSlug(token) }

// ValidPathSegment accepts a token used as one URL path segment; see job.ValidPathSegment.
func ValidPathSegment(token string) error { return job.ValidPathSegment(token) }

// Adapter is one source kind. Fetch does I/O; Normalize is pure, so it is tested on
// recorded payloads.
type Adapter interface {
	Kind() string
	// Fetch returns the source's full current list of postings.
	Fetch(ctx context.Context, src store.Source) ([]RawPosting, error)
	Normalize(raw RawPosting) (NormalizedJob, error)
}

// Registry maps a source kind to its adapter.
type Registry map[string]Adapter

// NewRegistry indexes adapters by kind.
func NewRegistry(adapters ...Adapter) Registry {
	r := Registry{}
	for _, a := range adapters {
		r[a.Kind()] = a
	}
	return r
}

// Get returns the adapter for kind.
func (r Registry) Get(kind string) (Adapter, error) {
	a, ok := r[kind]
	if !ok {
		return nil, fmt.Errorf("no adapter for source kind %q", kind)
	}
	return a, nil
}
