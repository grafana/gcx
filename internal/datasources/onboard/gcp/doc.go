// Package gcp implements the Google Cloud side of `gcx datasources onboard
// gcp`: the plan file, the preflight rights checks and, in later phases,
// discovery, account design and apply. See
// docs/rfcs/2026-12-18-gcp-datasources-onboarding.md for the design.
//
// Everything here is independent of the command layer so it can be tested
// with injected runners and fakes instead of a real Google Cloud project.
package gcp
