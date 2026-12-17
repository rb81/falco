// This file tests the hardware check: reading the engine's device list, and
// explaining why no GPU is used from what is visible on the machine.
package embed

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParseDevices checks GPU names are read and CPU entries and noise are not.
func TestParseDevices(t *testing.T) {
	out := "ggml_vulkan: Found 1 Vulkan devices\nAvailable devices:\n  Vulkan0: Intel(R) Graphics (RPL-U) (14000 MiB, 13000 MiB free)\n  CPU0: Some CPU (8000 MiB, 8000 MiB free)\n"
	got := parseDevices(out)
	if len(got) != 1 || got[0] != "Intel(R) Graphics (RPL-U)" {
		t.Fatalf("got %q", got)
	}
	if got := parseDevices("Available devices:\n  (none)\n"); len(got) != 0 {
		t.Fatalf("none: %q", got)
	}
}

// TestListDevicesRunsTheEngine runs the test program as the engine.
func TestListDevicesRunsTheEngine(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got := listDevices(context.Background(), exe); len(got) != 1 || got[0] != "Test GPU (RPL)" {
		t.Fatalf("got %q", got)
	}
	if got := listDevices(context.Background(), filepath.Join(t.TempDir(), "missing")); len(got) != 0 {
		t.Fatalf("missing engine: %q", got)
	}
}

// TestGPUHelp checks each reason is named: no device, a Vulkan library only,
// and no library.
func TestGPUHelp(t *testing.T) {
	dir := t.TempDir()
	oldNodes, oldLibs := gpuNodes, vulkanLibs
	t.Cleanup(func() { gpuNodes, vulkanLibs = oldNodes, oldLibs })
	gpuNodes, vulkanLibs = filepath.Join(dir, "renderD*"), []string{dir}
	if h := gpuHelp(); !strings.Contains(h, "--device /dev/dri") {
		t.Fatalf("no device: %q", h)
	}
	if err := os.WriteFile(filepath.Join(dir, "renderD128"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if h := gpuHelp(); !strings.Contains(h, "mesa-vulkan-drivers") || !strings.Contains(h, "libvulkan1") {
		t.Fatalf("no library: %q", h)
	}
	if err := os.WriteFile(filepath.Join(dir, "libvulkan.so.1"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if h := gpuHelp(); !strings.Contains(h, "no Vulkan driver") {
		t.Fatalf("library present: %q", h)
	}
}

// TestHardwareAndAcceleratorSetting checks the setting is validated and that
// CPU only reports the CPU even when a GPU is visible.
func TestHardwareAndAcceleratorSetting(t *testing.T) {
	ctx := context.Background()
	s, _, eng := fixture(t)
	exe, _ := os.Executable()
	s.ConfigureRuntime("", exe)
	st, _ := s.GetSettings(ctx)
	if st.Accelerator != AcceleratorAuto {
		t.Fatalf("default %q", st.Accelerator)
	}
	if h := s.Hardware(ctx, st); h.RunningOn != "GPU" || len(h.Devices) != 1 {
		t.Fatalf("auto: %+v", h)
	}
	if _, err := s.Configure(ctx, Update{Accelerator: ptr("quantum")}); err == nil {
		t.Fatal("unknown accelerator accepted")
	}
	st, err := s.Configure(ctx, Update{Accelerator: ptr(AcceleratorCPU)})
	if err != nil {
		t.Fatal(err)
	}
	if h := s.Hardware(ctx, st); h.RunningOn != "CPU" {
		t.Fatalf("cpu: %+v", h)
	}
	if _, err := s.step(ctx); err != nil || !eng.cpuOnly {
		t.Fatalf("worker did not pass CPU only: %v", err)
	}
}
