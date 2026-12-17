// This file finds out what hardware the embedding engine can use. The engine is
// the Vulkan build of llama.cpp: with a GPU and its Vulkan driver visible it
// uses the GPU, otherwise it runs on the CPU. Falco asks the engine itself
// which devices it sees (--list-devices), so the answer is exactly what will be
// used. When no device is found, a cheap look at the machine explains the
// usual reason, so the settings page can say what to change. Nothing here
// sends data anywhere; it only reads device files and runs the local engine.
package embed

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Where to look for GPU render nodes and the Vulkan loader. They are variables
// so tests can point them at a temporary folder.
var (
	gpuNodes   = "/dev/dri/renderD*"
	vulkanLibs = []string{"/usr/lib64", "/usr/lib", "/lib64", "/lib", "/usr/lib/x86_64-linux-gnu", "/usr/lib/aarch64-linux-gnu", "/lib/x86_64-linux-gnu", "/lib/aarch64-linux-gnu"}
)

// listTimeout bounds the device probe, so a stuck GPU driver cannot hang the page.
const listTimeout = 30 * time.Second

// deviceTTL is how long a device list is trusted, so a newly installed driver is noticed.
const deviceTTL = 2 * time.Minute

// deviceLine matches one device in the engine's list, such as
// "  Vulkan0: Intel(R) Graphics (RPL-U) (14000 MiB, 13000 MiB free)".
var deviceLine = regexp.MustCompile(`^\s+([A-Za-z]+)[0-9]+: (.+?)(?: \([0-9]+ MiB, [0-9]+ MiB free\))?\s*$`)

// parseDevices reads the engine's --list-devices output and returns the names
// of the GPUs (CPU entries are not GPUs and are left out).
func parseDevices(out string) []string {
	var names []string
	for _, line := range strings.Split(out, "\n") {
		m := deviceLine.FindStringSubmatch(line)
		if m == nil || strings.EqualFold(m[1], "CPU") {
			continue
		}
		names = append(names, m[2])
	}
	return names
}

// listDevices runs the engine's own device list and returns the GPU names. An
// engine that does not know the option, or fails, yields no devices.
func listDevices(ctx context.Context, binary string) []string {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--list-devices")
	cmd.Dir = os.TempDir()
	cmd.Env = []string{"HOME=" + os.TempDir(), "LC_ALL=C.UTF-8", "LD_LIBRARY_PATH=" + filepath.Dir(binary), "PATH=/usr/bin:/bin"}
	out, _ := cmd.CombinedOutput()
	return parseDevices(string(out))
}

// gpuHelp says why no GPU was found, from what is visible on this machine, or
// "" when nothing obvious is wrong (the engine simply saw no usable device).
func gpuHelp() string {
	nodes, _ := filepath.Glob(gpuNodes)
	if len(nodes) == 0 {
		return "No GPU device is visible here. In a container, pass the device in (for example --device /dev/dri)."
	}
	usable := false
	for _, n := range nodes {
		if f, err := os.OpenFile(n, os.O_RDWR, 0); err == nil {
			f.Close()
			usable = true
			break
		}
	}
	if !usable {
		return "A GPU device is visible but this process may not open it. Give the container access to its group (for example --group-add keep-groups)."
	}
	for _, dir := range vulkanLibs {
		if m, _ := filepath.Glob(filepath.Join(dir, "libvulkan.so.1")); len(m) > 0 {
			return "The GPU is reachable but no Vulkan driver for it was found. Install your GPU's Vulkan driver (on Debian: mesa-vulkan-drivers)."
		}
	}
	return "The Vulkan library is not installed. Install it with your GPU's Vulkan driver (on Debian: libvulkan1 and mesa-vulkan-drivers)."
}

// Hardware is what the page shows about acceleration.
type Hardware struct {
	// Devices are the GPUs the engine can use; empty means the CPU is used.
	Devices []string
	// RunningOn is "GPU", "CPU" or "" when the engine is not installed yet.
	RunningOn string
	// Help explains why no GPU is used, when that is fixable.
	Help string
}

// Hardware reports the devices the engine sees and what it will run on. The
// device list is cached for a couple of minutes.
func (s *Service) Hardware(ctx context.Context, st Settings) Hardware {
	var h Hardware
	if !s.EngineReady() {
		return h
	}
	bin := s.BinaryPath()
	s.mu.Lock()
	if s.devicesFor != bin || time.Since(s.devicesAt) > deviceTTL {
		s.mu.Unlock()
		devs := listDevices(ctx, bin)
		s.mu.Lock()
		s.devices, s.devicesFor, s.devicesAt = devs, bin, time.Now()
	}
	h.Devices = append([]string(nil), s.devices...)
	s.mu.Unlock()
	switch {
	case st.Accelerator == AcceleratorCPU:
		h.RunningOn = "CPU"
	case len(h.Devices) > 0 && s.engine.Note() == "":
		h.RunningOn = "GPU"
	default:
		h.RunningOn = "CPU"
	}
	if len(h.Devices) == 0 && st.Accelerator != AcceleratorCPU {
		h.Help = gpuHelp()
	}
	return h
}
