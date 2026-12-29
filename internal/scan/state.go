package scan

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// forgetAfter is how long a workload must be fine before a new failure of it is
// reported again. A crash loop looks healthy for a moment after each restart.
const forgetAfter = time.Hour

// State remembers when each reported problem was last seen.
type State struct {
	Seen map[string]time.Time `json:"seen"`
}

// LoadState reads a state file. A file that does not exist is an empty state.
func LoadState(path string) (*State, error) {
	s := &State{Seen: map[string]time.Time{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("%s is not a scan state file: %w", path, err)
	}
	if s.Seen == nil {
		s.Seen = map[string]time.Time{}
	}
	return s, nil
}

// Save replaces the file in one step, so an interrupted run leaves the old one.
func (s *State) Save(path string) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".scan-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(b); err == nil {
		err = tmp.Close()
	} else {
		tmp.Close()
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// fresh splits off the problems that were reported before, and forgets those
// that have been gone for a while.
func (s *State) fresh(items []Item, now time.Time) (out []Item, known int) {
	for k, at := range s.Seen {
		if now.Sub(at) > forgetAfter {
			delete(s.Seen, k)
		}
	}
	out = []Item{} // never null in JSON
	for _, it := range items {
		k := it.Target.String()
		if _, ok := s.Seen[k]; ok {
			s.Seen[k] = now
			known++
			continue
		}
		out = append(out, it)
	}
	return out, known
}

// report marks problems as reported.
func (s *State) report(items []Item, now time.Time) {
	for _, it := range items {
		s.Seen[it.Target.String()] = now
	}
}
