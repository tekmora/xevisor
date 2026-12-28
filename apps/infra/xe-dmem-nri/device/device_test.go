package device_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/tekmora/xevisor/apps/infra/xe-dmem-nri/device"
)

const bdf = "0000:03:00.0"

// fakeSys builds a sysfs tree shaped like the real one: /sys/dev/char/M:m is a
// symlink to the DRM node directory, whose "device" entry points at the PCI
// device, whose "driver" entry points at the bound KMD.
func fakeSys(t *testing.T, driver, capacity string) *device.Resolver {
	t.Helper()
	root := t.TempDir()
	sysRoot := filepath.Join(root, "sys")
	cgRoot := filepath.Join(root, "cgroup")

	pciDir := filepath.Join(sysRoot, "devices", "pci0000:00", bdf)
	drmDir := filepath.Join(pciDir, "drm", "renderD128")
	drvDir := filepath.Join(sysRoot, "bus", "pci", "drivers", driver)
	charDir := filepath.Join(sysRoot, "dev", "char")
	for _, d := range []string{drmDir, drvDir, charDir, cgRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	mustLink(t, drvDir, filepath.Join(pciDir, "driver"))
	mustLink(t, pciDir, filepath.Join(drmDir, "device"))
	mustLink(t, drmDir, filepath.Join(charDir, "226:128"))

	if capacity != "" {
		if err := os.WriteFile(filepath.Join(cgRoot, "dmem.capacity"), []byte(capacity), 0o600); err != nil {
			t.Fatalf("write dmem.capacity: %v", err)
		}
	}
	return &device.Resolver{SysRoot: sysRoot, CgroupRoot: cgRoot}
}

func mustLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func TestResolveSingleRegion(t *testing.T) {
	r := fakeSys(t, "xe", "drm/"+bdf+"/vram0 12809404416\n")
	got, err := r.Resolve(226, 128)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Key != "drm/"+bdf+"/vram0" || got.Capacity != 12809404416 {
		t.Fatalf("got %+v", got)
	}
}

// A "stolen" region is system memory carved out for the GPU, not VRAM, and
// must never be selected or counted as a second region.
func TestResolveIgnoresStolen(t *testing.T) {
	r := fakeSys(t, "xe", "drm/"+bdf+"/stolen0 268435456\ndrm/"+bdf+"/vram0 12809404416\n")
	got, err := r.Resolve(226, 128)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Key != "drm/"+bdf+"/vram0" {
		t.Fatalf("selected %q", got.Key)
	}
}

// Multi-tile cards are refused rather than guessed at.
func TestResolveMultipleRegions(t *testing.T) {
	r := fakeSys(t, "xe", "drm/"+bdf+"/vram0 1000\ndrm/"+bdf+"/vram1 1000\n")
	if _, err := r.Resolve(226, 128); !errors.Is(err, device.ErrMultiRegion) {
		t.Fatalf("want ErrMultiRegion, got %v", err)
	}
}

func TestResolveNoMatchingRegion(t *testing.T) {
	r := fakeSys(t, "xe", "drm/0000:09:00.0/vram0 1000\n")
	if _, err := r.Resolve(226, 128); !errors.Is(err, device.ErrNoRegion) {
		t.Fatalf("want ErrNoRegion, got %v", err)
	}
}

func TestResolveNonXeDriver(t *testing.T) {
	r := fakeSys(t, "i915", "drm/"+bdf+"/vram0 1000\n")
	if _, err := r.Resolve(226, 128); !errors.Is(err, device.ErrNotXe) {
		t.Fatalf("want ErrNotXe, got %v", err)
	}
}

func TestResolveMissingCapacityFile(t *testing.T) {
	r := fakeSys(t, "xe", "")
	if _, err := r.Resolve(226, 128); err == nil {
		t.Fatal("missing dmem.capacity should error")
	}
}

func TestResolveUnknownDevice(t *testing.T) {
	r := fakeSys(t, "xe", "drm/"+bdf+"/vram0 1000\n")
	if _, err := r.Resolve(226, 129); err == nil {
		t.Fatal("unmapped render minor should error")
	}
}

func TestResolveRejectsNonRenderNode(t *testing.T) {
	r := fakeSys(t, "xe", "drm/"+bdf+"/vram0 1000\n")
	for _, tc := range [][2]int64{{226, 0}, {10, 200}, {1, 3}} {
		if _, err := r.Resolve(tc[0], tc[1]); err == nil {
			t.Fatalf("%d:%d should not resolve", tc[0], tc[1])
		}
	}
}

func TestIsRenderNode(t *testing.T) {
	cases := map[[2]int64]bool{
		{226, 128}: true,  // renderD128
		{226, 129}: true,  // renderD129
		{226, 0}:   false, // card0, a primary node
		{226, 127}: false,
		{225, 128}: false,
		{0, 0}:     false,
	}
	for in, want := range cases {
		if got := device.IsRenderNode(in[0], in[1]); got != want {
			t.Errorf("IsRenderNode(%d,%d) = %v want %v", in[0], in[1], got, want)
		}
	}
}

// Garbage lines must be skipped, not abort the parse.
func TestCapacitiesTolerantOfJunk(t *testing.T) {
	r := fakeSys(t, "xe", "\nnonsense\ndrm/"+bdf+"/vram0 notanumber\ndrm/"+bdf+"/vram0 12809404416\n")
	regions, err := r.Capacities()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(regions) != 1 || regions[0].Capacity != 12809404416 {
		t.Fatalf("got %+v", regions)
	}
}

// ParseRegionFile is the shared parser xe-vram-exporter reads dmem.current and
// dmem.max through. It must skip stolen regions, tolerate junk, keep numeric
// byte values, and flag the dmem.max "max" sentinel as Unlimited.
func TestParseRegionFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dmem.max")
	content := "drm/" + bdf + "/stolen0 268435456\n" +
		"drm/" + bdf + "/vram0 20166848512\n" +
		"drm/0000:04:00.0/vram0 max\n" +
		"junk\n" +
		"drm/" + bdf + "/vram1 notanumber\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := device.ParseRegionFile(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 values (stolen + junk skipped), got %+v", got)
	}
	if got[0].Key != "drm/"+bdf+"/vram0" || got[0].Bytes != 20166848512 || got[0].Unlimited {
		t.Fatalf("value[0] = %+v", got[0])
	}
	if got[1].Key != "drm/0000:04:00.0/vram0" || !got[1].Unlimited || got[1].Bytes != 0 {
		t.Fatalf("value[1] = %+v", got[1])
	}
}

func TestParseRegionFileMissing(t *testing.T) {
	if _, err := device.ParseRegionFile(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("missing file should error")
	}
}
