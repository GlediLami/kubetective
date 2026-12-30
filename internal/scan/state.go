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

// stateVersion goes up when a scan learns to look for more. A file without a
// version is from v1.6, which knew no updates, custom resources and risks.
const stateVersion = 2

// State remembers when each reported problem was last seen.
type State struct {
	Seen map[string]time.Time

	older bool // the file is from a version that looked for less
}

type stateFile struct {
	Version int                  `json:"version"`
	Seen    map[string]time.Time `json:"seen"`
}

func (s *State) MarshalJSON() ([]byte, error) { return json.Marshal(stateFile{stateVersion, s.Seen}) }

func (s *State) UnmarshalJSON(b []byte) error {
	var f stateFile
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	if f.Seen == nil {
		f.Seen = map[string]time.Time{}
	}
	s.Seen, s.older = f.Seen, f.Version < stateVersion
	return nil
}

// catchUp marks what an older version did not look for as known. It can be weeks
// old, and a chat would get all of it as new. One line says how much it is.
func (s *State) catchUp(updates []Item, custom []customFault, risks []Risk, now time.Time) (string, int) {
	if !s.older {
		return "", 0
	}
	s.older = false
	for _, it := range updates {
		s.mark(now, append(it.seen, it.id())...)
	}
	for _, f := range custom {
		s.mark(now, append(f.alsoKeys, customKey(f))...)
	}
	n := len(updates) + len(custom) + len(risks)
	for _, k := range risks {
		s.mark(now, k.stateKey())
	}
	if n == 0 {
		return "", 0
	}
	return fmt.Sprintf("this version also looks for failed updates, custom resources that are not ready, and risks. It found %d, %d and %d of them. They count as known from now on, because they can be old. To see them, scan once without --state", len(updates), len(custom), len(risks)), n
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
		if _, ok := s.Seen[it.id()]; ok {
			s.mark(now, append(it.seen, it.id())...)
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
		if it.Type != TypeCustom { // that line stands for many objects
			s.mark(now, it.id())
		}
		s.mark(now, it.seen...)
	}
}

// keep renews what was reported before, and adds nothing.
func (s *State) keep(now time.Time, keys ...string) {
	for _, k := range keys {
		if at, ok := s.Seen[k]; ok && now.Sub(at) <= forgetAfter {
			s.Seen[k] = now
		}
	}
}

func (s *State) mark(now time.Time, keys ...string) {
	for _, k := range keys {
		s.Seen[k] = now
	}
}

// freshCustom is fresh for custom resources. Each object counts by itself, so one
// more behind the same reason is new, and another reason for a known one is not.
func (s *State) freshCustom(faults []customFault, now time.Time) (out []customFault, known int) {
	lines := map[string]bool{}
	for _, f := range faults {
		if _, ok := s.Seen[customKey(f)]; ok {
			s.mark(now, append(f.alsoKeys, customKey(f))...)
			lines[f.kind+" "+f.reason] = true
			continue
		}
		out = append(out, f)
	}
	return out, len(lines)
}
