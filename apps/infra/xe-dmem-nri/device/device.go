// Package device resolves an allocated DRM render node to its dmem cgroup
// region and that region's capacity, entirely from read-only host sysfs.
package device

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DRMMajor is the character-device major shared by all DRM nodes; render
// nodes are the minors at or above RenderMinorBase.
const (
	DRMMajor        int64 = 226
	RenderMinorBase int64 = 128
)

// Driver is the only KMD this build supports. i915 exposes no dmem regions.
const Driver = "xe"

var (
	// ErrNoRegion means the card exposes no vram region in dmem.capacity.
	ErrNoRegion = errors.New("no vram dmem region for device")
	// ErrMultiRegion means the card is multi-tile; v1 refuses to guess a split.
	ErrMultiRegion = errors.New("multiple vram dmem regions for device")
	// ErrNotXe means the render node belongs to a non-xe driver.
	ErrNotXe = errors.New("render device is not driven by xe")
)

// Region is a resolved dmem region and its hard capacity.
type Region struct {
	Key      string // e.g. "drm/0000:03:00.0/vram0"
	Capacity uint64
}

// RegionValue is one parsed "drm/<BDF>/<region> <value>" line from any dmem
// cgroup file (dmem.capacity / dmem.current / dmem.max). Unlimited is true when
// the value was the literal "max" — the dmem.max form on an uncapped cgroup.
type RegionValue struct {
	Key       string // e.g. "drm/0000:03:00.0/vram0"
	Bytes     uint64
	Unlimited bool
}

// Resolver reads host sysfs and the cgroup root through injectable prefixes so
// the whole resolution path is unit-testable without a GPU.
type Resolver struct {
	SysRoot    string // bind mount of /sys
	CgroupRoot string // bind mount of /sys/fs/cgroup
}

// IsRenderNode reports whether a major/minor pair is a DRM render node.
func IsRenderNode(major, minor int64) bool {
	return major == DRMMajor && minor >= RenderMinorBase
}

// Resolve maps a render node's device numbers to its single vram dmem region.
func (r *Resolver) Resolve(major, minor int64) (Region, error) {
	if !IsRenderNode(major, minor) {
		return Region{}, fmt.Errorf("%d:%d is not a DRM render node", major, minor)
	}

	bdf, err := r.pciAddress(major, minor)
	if err != nil {
		return Region{}, err
	}
	if err := r.checkDriver(major, minor); err != nil {
		return Region{}, err
	}
	return r.region(bdf)
}

// pciAddress resolves /sys/dev/char/<major>:<minor>/device to a PCI BDF.
func (r *Resolver) pciAddress(major, minor int64) (string, error) {
	link := filepath.Join(r.SysRoot, "dev", "char", fmt.Sprintf("%d:%d", major, minor), "device")
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", link, err)
	}
	bdf := filepath.Base(target)
	if !isPCIAddress(bdf) {
		return "", fmt.Errorf("%q is not a PCI address", bdf)
	}
	return bdf, nil
}

// checkDriver requires the render node's PCI device to be bound to xe.
func (r *Resolver) checkDriver(major, minor int64) error {
	link := filepath.Join(r.SysRoot, "dev", "char", fmt.Sprintf("%d:%d", major, minor), "device", "driver")
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		return fmt.Errorf("resolve driver of %d:%d: %w", major, minor, err)
	}
	if name := filepath.Base(target); name != Driver {
		return fmt.Errorf("%w: %s", ErrNotXe, name)
	}
	return nil
}

// region selects the one vram region belonging to bdf from dmem.capacity.
func (r *Resolver) region(bdf string) (Region, error) {
	regions, err := r.Capacities()
	if err != nil {
		return Region{}, err
	}

	prefix := "drm/" + bdf + "/vram"
	var found []Region
	for _, reg := range regions {
		if strings.HasPrefix(reg.Key, prefix) {
			found = append(found, reg)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return Region{}, fmt.Errorf("%w: %s", ErrNoRegion, bdf)
	default:
		return Region{}, fmt.Errorf("%w: %s (%d)", ErrMultiRegion, bdf, len(found))
	}
}

// Capacities parses the root cgroup's dmem.capacity. "stolen" regions are
// system memory carved out for the GPU, never allocatable VRAM.
func (r *Resolver) Capacities() ([]Region, error) {
	values, err := ParseRegionFile(filepath.Join(r.CgroupRoot, "dmem.capacity"))
	if err != nil {
		return nil, err
	}
	var out []Region
	for _, v := range values {
		if v.Unlimited { // capacity is never "max"; skip defensively
			continue
		}
		out = append(out, Region{Key: v.Key, Capacity: v.Bytes})
	}
	return out, nil
}

// ParseRegionFile parses a cgroup-v2 dmem file (dmem.capacity / dmem.current /
// dmem.max) into its per-region values. This is the single shared parser for
// the "drm/<BDF>/<region> <value>" line format; xe-vram-exporter reads
// dmem.current and dmem.max through it so the region selection and stolen-skip
// rules stay in one place.
func ParseRegionFile(path string) ([]RegionValue, error) {
	f, err := os.Open(path) // #nosec G304 -- path is operator-configured, not tenant input
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	values, err := parseRegionValues(f)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return values, nil
}

// parseRegionValues does the line parsing. "stolen" regions (system memory
// carved out for the GPU, never allocatable VRAM) are skipped; a "max" value
// yields Unlimited=true; malformed numeric lines are skipped, never fatal.
func parseRegionValues(r io.Reader) ([]RegionValue, error) {
	var out []RegionValue
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 || strings.Contains(fields[0], "stolen") {
			continue
		}
		if fields[1] == "max" {
			out = append(out, RegionValue{Key: fields[0], Unlimited: true})
			continue
		}
		size, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		out = append(out, RegionValue{Key: fields[0], Bytes: size})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// isPCIAddress checks the canonical DDDD:BB:DD.F form.
func isPCIAddress(s string) bool {
	if len(s) != 12 || s[4] != ':' || s[7] != ':' || s[10] != '.' {
		return false
	}
	for i, c := range s {
		if i == 4 || i == 7 || i == 10 {
			continue
		}
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}
