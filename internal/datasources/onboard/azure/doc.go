// Package azure implements the Azure side of `gcx datasources onboard azure`:
// the plan model with its least-privilege rules, the plan builder and, in later
// commits, preflight checks and apply. It mirrors the gcp package and reuses
// the cloud-neutral flow package.
//
// Least privilege: roles are granted on resource groups by default. A grant on
// a whole subscription is valid only when the plan records an explicit opt-in.
//
// Nothing here depends on the command layer, so it is tested with injected
// runners and fakes instead of a real Azure tenant.
package azure
