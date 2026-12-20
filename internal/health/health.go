// Package health tracks listener failures for /healthz.
package health

import (
	"fmt"
	"sort"
	"sync"
)

type Status struct {
	mu     sync.Mutex
	failed map[string]error
}

func New() *Status { return &Status{failed: make(map[string]error)} }

// Fail marks the named listener as failed.
func (s *Status) Fail(name string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed[name] = err
}

// Problems lists every failed listener, sorted by name.
func (s *Status) Problems() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.failed))
	for name, err := range s.failed {
		out = append(out, fmt.Sprintf("%s: %v", name, err))
	}
	sort.Strings(out)
	return out
}

// Clear removes a failure after recovery or an intentional stop.
func (s *Status) Clear(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failed, name)
}
