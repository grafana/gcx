// Package flow holds the cloud-neutral parts of `gcx datasources onboard`: the
// external command runner, preflight report types, the confirmation gate and
// credential redaction. The Google Cloud and Azure packages build on it so a
// fix to a shared rule lands once.
//
// Nothing here depends on the command layer or on a specific cloud.
package flow
