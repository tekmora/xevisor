// Package policy parses and validates the xe-dmem pod annotation contract.
package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// Annotation is the single public interface of the plugin.
const Annotation = "gpu.example.invalid/xe-dmem"

// Version is the only annotation schema version this build accepts.
const Version = 1

// MinBytes is the smallest accepted budget. Below this the xe driver spends
// the whole allowance on driver-internal allocations and every workload
// thrashes, so a smaller value is always an operator mistake.
const MinBytes uint64 = 256 << 20

// Errors surfaced to the caller as fail-open reasons; never as NRI errors.
var (
	ErrVersion      = errors.New("unsupported annotation version")
	ErrNoContainers = errors.New("annotation declares no containers")
	ErrTooSmall     = errors.New("maxBytes below minimum")
)

// Pod is the decoded annotation value.
type Pod struct {
	Version    int                  `json:"version"`
	Containers map[string]Container `json:"containers"`
}

// Container is the per-container budget.
type Container struct {
	MaxBytes uint64 `json:"maxBytes"`
}

// Parse decodes and fully validates the raw annotation value. Unknown fields
// are rejected so a typo can never silently mean "unlimited".
func Parse(raw string) (*Pod, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.DisallowUnknownFields()

	var p Pod
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if dec.More() {
		return nil, errors.New("trailing content after JSON object")
	}
	if p.Version != Version {
		return nil, fmt.Errorf("%w: %d", ErrVersion, p.Version)
	}
	if len(p.Containers) == 0 {
		return nil, ErrNoContainers
	}
	for name, c := range p.Containers {
		if name == "" {
			return nil, errors.New("empty container name")
		}
		if c.MaxBytes < MinBytes {
			return nil, fmt.Errorf("%w: container %q maxBytes=%d < %d", ErrTooSmall, name, c.MaxBytes, MinBytes)
		}
	}
	return &p, nil
}

// Lookup returns the budget declared for containerName, if any.
func (p *Pod) Lookup(containerName string) (uint64, bool) {
	c, ok := p.Containers[containerName]
	if !ok {
		return 0, false
	}
	return c.MaxBytes, true
}
