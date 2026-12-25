// This file is the port-ownership check for systems without /proc: the kernel
// there does not expose which process holds a socket, so the check is reported
// as unavailable and the caller trusts the engine's answer as before. The
// loopback-only listener and the random per-run key remain the safeguards
// there; see docs/embeddings.md.

//go:build !linux

package embed

// portCheckOptional says whether a health answer may be trusted when socket
// ownership cannot be determined. Off Linux there is no way to determine it,
// so the answer is trusted as before; the loopback-only listener and the
// random per-run key remain the safeguards there (see docs/embeddings.md).
const portCheckOptional = true

// portHeldBy reports the check as unavailable off Linux (see port_linux.go).
func portHeldBy(pid, port int) (held, checked bool) { return false, false }
