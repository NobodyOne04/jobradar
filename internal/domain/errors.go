// Package domain holds what every layer shares: the sentinel errors a use case reports and an
// adapter produces (ADR 0016). It imports nothing from this module.
package domain

import "errors"

var (
	// ErrNotFound means the entity asked for does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict means the change clashes with existing data (a unique constraint).
	ErrConflict = errors.New("conflict")
)
