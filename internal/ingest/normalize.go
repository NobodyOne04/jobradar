package ingest

import "github.com/NobodyOne04/jobradar/internal/domain/job"

// The pure normalization functions live in domain/job (ADR 0016). These forwards keep the
// call sites compiling until the ingest slice moves (ADR-0016.5).

// CompanyKey is the company name normalized for matching across sources.
func CompanyKey(name string) string { return job.CompanyKey(name) }

// DedupKey identifies the same job across sources; see job.DedupKey.
func DedupKey(companyKey, title, location string) string {
	return job.DedupKey(companyKey, title, location)
}

// ContentHash changes whenever a field the matcher reads changes.
func ContentHash(j NormalizedJob, companyName, descriptionText string) string {
	return job.ContentHash(j, companyName, descriptionText)
}

// PayloadHash detects unchanged postings without normalizing them again.
func PayloadHash(payload []byte) string { return job.PayloadHash(payload) }

// HTMLToText turns a job description's HTML into plain text, one block per line.
func HTMLToText(s string) string { return job.HTMLToText(s) }
