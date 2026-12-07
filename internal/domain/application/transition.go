// Package application is the domain of application tracking (ADR 0008): the status rules.
package application

import (
	"errors"
	"fmt"
)

// Discovered is the status of a job with no application row; it is never stored.
const Discovered = "discovered"

// forward is the pipeline order; a move to a later stage may skip stages.
var forward = map[string]int{"saved": 1, "applied": 2, "interview": 3, "offer": 4}

// terminal statuses can be reached from anywhere; leaving them is a correction.
var terminal = map[string]bool{"rejected": true, "archived": true}

// Valid reports whether s is a status that can be set.
func Valid(s string) bool { return forward[s] > 0 || terminal[s] }

// ErrInvalid means the request itself is wrong (unknown status, a time in the future).
var ErrInvalid = errors.New("invalid change")

// ErrBackwards means the move needs force: true (a correction).
var ErrBackwards = errors.New("moving backwards needs force")

// Transition says whether from -> to is allowed. from is Discovered for a job without a row.
// Forward moves and moves to rejected or archived are free; anything else is a correction and
// needs force. The same status again is allowed (it may carry a note).
func Transition(from, to string, force bool) error {
	if !Valid(to) {
		return fmt.Errorf("%w: unknown status %q", ErrInvalid, to)
	}
	if from != Discovered && !Valid(from) {
		return fmt.Errorf("%w: unknown status %q", ErrInvalid, from)
	}
	switch {
	case from == to, terminal[to], from == Discovered:
		return nil
	case !terminal[from] && forward[to] > forward[from]:
		return nil
	case force:
		return nil
	default:
		return fmt.Errorf("%s -> %s: %w", from, to, ErrBackwards)
	}
}
