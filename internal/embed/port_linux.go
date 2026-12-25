// This file checks, on Linux, that the port the engine answers on really
// belongs to the child Falco started: the listening socket's inode must appear
// among the child's open files under /proc. The port is chosen free and then
// released before the engine binds it, so another local user's process could
// grab it in between and answer in the engine's place, receiving the run key
// and every text sent to the "engine". Kernel socket ownership cannot be
// faked by such an impostor.

//go:build linux

package embed

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// portCheckOptional says whether a health answer may be trusted when socket
// ownership cannot be determined. On Linux it may not: the start fails
// instead, so an impostor never receives the run key.
const portCheckOptional = false

// portHeldBy reports whether the process pid holds a socket listening on the
// given port. checked is false when socket ownership cannot be determined
// (the kernel tables or the process's files are unreadable), and the caller
// then refuses the start (see portCheckOptional).
func portHeldBy(pid, port int) (held, checked bool) {
	inodes, err := listenInodes(port)
	if err != nil {
		return false, false
	}
	if len(inodes) == 0 {
		// Nothing is listening on the port, so the pid cannot hold it.
		return false, true
	}
	fdDir := "/proc/" + strconv.Itoa(pid) + "/fd"
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// The process is gone, and a dead process holds no socket.
			return false, true
		}
		return false, false
	}
	for _, e := range entries {
		link, err := os.Readlink(fdDir + "/" + e.Name())
		if err != nil {
			continue
		}
		if rest, ok := strings.CutPrefix(link, "socket:["); ok {
			if inodes[strings.TrimSuffix(rest, "]")] {
				return true, true
			}
		}
	}
	return false, true
}

// kernelTables are the kernel TCP tables listenInodes reads. They are a
// variable so a test can point them at unreadable paths and exercise the
// unverifiable case.
var kernelTables = []string{"/proc/net/tcp", "/proc/net/tcp6"}

// listenInodes returns the inodes of every socket listening on the port, from
// the kernel's TCP tables. Any local address counts: a process bound to all
// interfaces receives loopback traffic too. A table that does not exist (a
// kernel without IPv6 has no tcp6 table) is skipped; when no table can be
// read at all, ownership cannot be determined and an error is returned.
func listenInodes(port int) (map[string]bool, error) {
	inodes := make(map[string]bool)
	read := 0
	for _, table := range kernelTables {
		data, err := os.ReadFile(table)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		read++
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 10 || fields[3] != "0A" { // 0A is the LISTEN state
				continue
			}
			_, hexPort, ok := strings.Cut(fields[1], ":")
			if !ok {
				continue
			}
			p, err := strconv.ParseUint(hexPort, 16, 32)
			if err != nil || int(p) != port {
				continue
			}
			inodes[fields[9]] = true
		}
	}
	if read == 0 {
		return nil, errors.New("no kernel TCP table is readable")
	}
	return inodes, nil
}
