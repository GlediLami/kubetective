// Package record persists investigations as append-only JSONL incident
// records (one Observation per line) - the replay and benchmark substrate.
// A replay runs the pipeline over recorded observations instead of live
// collectors, so investigations are reproducible and debuggable
// .
package record

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

const RecordVersion = 1

// DefaultDir is where incident records live: $KUBETECTIVE_INCIDENTS_DIR, else
// $KUBETECTIVE_HOME/incidents, else ~/.kubetective/incidents. It follows
// KUBETECTIVE_HOME like the config file does, so doctor and the store agree.
func DefaultDir() string {
	if d := os.Getenv("KUBETECTIVE_INCIDENTS_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("KUBETECTIVE_HOME"); d != "" {
		return filepath.Join(d, "incidents")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".kubetective/incidents"
	}
	return filepath.Join(home, ".kubetective", "incidents")
}

type Store struct{ dir string }

func NewStore(dir string) *Store { return &Store{dir: dir} }

func NewDefaultStore() *Store { return NewStore(DefaultDir()) }

// line is one JSONL record. Meta is the first line of a file.
type line struct {
	Type        string             `json:"type"` // meta | observation | result | action.audit | ...
	Meta        *incidentMetaLine  `json:"meta,omitempty"`
	Observation *model.Observation `json:"observation,omitempty"`
	// Result is lazy-parsed: the file is an append-only log that also carries
	// foreign line kinds (action.audit etc.) whose fields must never break
	// replay (regression: audit's string "result" field collided here).
	Result     json.RawMessage   `json:"result,omitempty"`
	Resolution *model.Resolution `json:"resolution,omitempty"`

	// Fields of an action.audit line, which carries "kind" and no "type".
	Kind      string `json:"kind,omitempty"`
	User      string `json:"user,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
	Error     string `json:"error,omitempty"`
}

type incidentMetaLine struct {
	IncidentID    string `json:"incident_id"`
	RecordVersion int    `json:"record_version"`
	EngineVersion string `json:"engine_version"`
	Target        string `json:"target,omitempty"`
	ClusterID     string `json:"cluster_id,omitempty"`  // memory scoping (v0.9)
	ClusterUID    string `json:"cluster_uid,omitempty"` // of the namespace kube-system
	Created       string `json:"created"`
}

// BuildIncident wraps an investigation result into an Incident for saving.
func BuildIncident(engineVersion string, req *api.InvestigationRequest, res *api.InvestigationResult, clusterID string) *model.Incident {
	return &model.Incident{
		ID: fmt.Sprintf("incident-%d-%s", time.Now().Unix(), slug(req.Target)),
		Meta: model.IncidentMeta{
			ClusterID:     clusterID,
			EngineVersion: engineVersion,
			RecordVersion: RecordVersion,
			Target:        req.Target.String(),
		},
		Observations: res.Observations,
		Result: &model.IncidentResultRecord{
			Hypotheses: res.Hypotheses,
			Findings:   res.Findings,
			Changes:    res.Changes,
			Gaps:       res.EvidenceGaps,
		},
	}
}

func slug(r model.ResourceRef) string {
	name := r.Name
	if name == "" {
		name = r.Namespace
	}
	if name == "" {
		name = "cluster"
	}
	name = strings.ToLower(name)
	name = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '-'
	}, name)
	return strings.Trim(name, "-")
}

// Save writes the incident as JSONL and returns its file path. Files and the
// store directory are created 0600/0700: incident records may carry
// container log snippets and pod identity facts, so they stay owner-only
// (security review v1.0 finding).
//
// The id becomes the file name, so Save refuses one that could leave the
// store directory. The callers build safe ids; this keeps it true for new ones.
func (s *Store) Save(inc *model.Incident) (string, error) {
	if err := checkID(inc.ID); err != nil {
		return "", err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(s.dir, inc.ID+".jsonl")
	// Written under another name first: nobody lists, reads or removes half a record.
	f, err := os.CreateTemp(s.dir, ".new-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name()) // gone after the rename
	defer f.Close()
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)

	meta := incidentMetaLine{
		IncidentID:    inc.ID,
		RecordVersion: inc.Meta.RecordVersion,
		EngineVersion: inc.Meta.EngineVersion,
		Target:        inc.Meta.Target,
		ClusterID:     inc.Meta.ClusterID,
		ClusterUID:    inc.Meta.ClusterUID,
		Created:       time.Now().UTC().Format(time.RFC3339),
	}
	if err := enc.Encode(line{Type: "meta", Meta: &meta}); err != nil {
		return "", err
	}
	for i := range inc.Observations {
		o := inc.Observations[i]
		if err := enc.Encode(line{Type: "observation", Observation: &o}); err != nil {
			return "", err
		}
	}
	if inc.Result != nil {
		raw, err := json.Marshal(inc.Result)
		if err != nil {
			return "", err
		}
		if err := enc.Encode(line{Type: "result", Result: raw}); err != nil {
			return "", err
		}
	}
	if err := w.Flush(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}

// ErrInvalidID is returned by LoadID and Save for anything that is not a plain record
// id inside the store.
var ErrInvalidID = errors.New("invalid incident id")

// LoadID reads an incident record by ID from the store dir only. Unlike Load
// it never accepts a path, so it is safe for ids that come from the network
// (REST and MCP). An id must be a single file name: no separators, no "..".
func (s *Store) LoadID(id string) (*model.Incident, error) {
	id = strings.TrimSuffix(id, ".jsonl")
	if err := checkID(id); err != nil {
		return nil, err
	}
	return s.Load(id)
}

// checkID refuses an id that is not a single file name. A colon names a drive
// or a stream on Windows.
func checkID(id string) error {
	if id == "" || id == "." || strings.ContainsAny(id, "/\\:") || strings.Contains(id, "..") {
		return fmt.Errorf("%w: %q", ErrInvalidID, id)
	}
	return nil
}

// Size returns the size of a record in bytes.
func (s *Store) Size(id string) (int64, error) {
	if err := checkID(id); err != nil {
		return 0, err
	}
	fi, err := os.Lstat(filepath.Join(s.dir, id+".jsonl"))
	if err != nil {
		return 0, err
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("%w: %q is not a file", ErrInvalidID, id)
	}
	return fi.Size(), nil
}

// Remove deletes one record.
func (s *Store) Remove(id string) error {
	if _, err := s.Size(id); err != nil {
		return err
	}
	return os.Remove(filepath.Join(s.dir, id+".jsonl"))
}

// Old returns the records created before a time, or without a time all but the
// newest keep records. The oldest comes first. Files whose name has no time in it
// are not records of an investigation and are left out.
func (s *Store) Old(before time.Time, keep int) ([]string, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, id := range all {
		if !Created(id).IsZero() {
			ids = append(ids, id)
		}
	}
	sort.SliceStable(ids, func(i, j int) bool { return Created(ids[i]).Before(Created(ids[j])) })
	n := len(ids) - keep
	if !before.IsZero() {
		n = sort.Search(len(ids), func(i int) bool { return !Created(ids[i]).Before(before) })
	}
	return ids[:max(n, 0)], nil
}

// Load reads an incident record by ID (from the store dir) or by direct path.
func (s *Store) Load(id string) (*model.Incident, error) {
	path := id
	if strings.ContainsAny(id, "/\\") {
		// Direct path: use as-is, appending .jsonl if the caller omitted it.
		if !strings.HasSuffix(path, ".jsonl") {
			path += ".jsonl"
		}
	} else {
		if !strings.HasSuffix(path, ".jsonl") {
			path += ".jsonl"
		}
		path = filepath.Join(s.dir, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Read(f, path)
}

// targetOf shortens the "namespace/shop/shop" of older versions.
func targetOf(s string) string {
	if p := strings.Split(s, "/"); len(p) == 3 && p[0] == "namespace" && p[1] == p[2] {
		return p[0] + "/" + p[2]
	}
	return s
}

// Read parses an incident record. name is used for the incident id and in
// error messages.
func Read(rd io.Reader, path string) (*model.Incident, error) {
	inc := &model.Incident{ID: strings.TrimSuffix(filepath.Base(path), ".jsonl")}
	explicit := false
	sc := bufio.NewScanner(rd)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		var l line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, lineNo, err)
		}
		switch l.Type {
		case "meta":
			if l.Meta != nil {
				inc.Meta.RecordVersion = l.Meta.RecordVersion
				inc.Meta.EngineVersion = l.Meta.EngineVersion
				inc.Meta.Target = targetOf(l.Meta.Target)
				inc.Meta.ClusterID = l.Meta.ClusterID
				inc.Meta.ClusterUID = l.Meta.ClusterUID
			}
		case "observation":
			if l.Observation != nil {
				inc.Observations = append(inc.Observations, *l.Observation)
			}
		case "result":
			if len(l.Result) > 0 {
				var rr model.IncidentResultRecord
				if err := json.Unmarshal(l.Result, &rr); err == nil {
					inc.Result = &rr
				}
			}
		case "resolution":
			if l.Resolution != nil {
				inc.Resolution, explicit = l.Resolution, true // the last one wins
			}
		case "":
			// A fix that was applied through kubetective is a resolution too,
			// unless a person wrote down a better one.
			var result string
			if l.Kind == "action.audit" && l.Error == "" && !explicit && json.Unmarshal(l.Result, &result) == nil && result != "" {
				at, _ := time.Parse(time.RFC3339, l.Timestamp)
				inc.Resolution = &model.Resolution{Note: result, By: l.User, At: at}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if inc.Meta.RecordVersion == 0 {
		inc.Meta.RecordVersion = RecordVersion
	}
	// Contract rule: records written by a NEWER engine are never read
	// speculatively. Loading one must fail loudly so the user installs the
	// matching kubetective instead of getting silently mis-shapen results.
	// Records from older engines (lower version) read fine: Load is a
	// forward-compatible, zero-migration read.
	if inc.Meta.RecordVersion > RecordVersion {
		return nil, fmt.Errorf("record %s: written with record version %d, this build supports <= %d (install a newer kubetective to read it)",
			filepath.Base(path), inc.Meta.RecordVersion, RecordVersion)
	}
	return inc, nil
}

// Resolve appends what fixed an incident to its record.
func (s *Store) Resolve(id string, r model.Resolution) error {
	inc, err := s.LoadID(id)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, inc.ID+".jsonl"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(f).Encode(line{Type: "resolution", Resolution: &r}); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Created reads the creation time out of an incident id. It is zero for ids
// that do not carry one.
func Created(id string) time.Time { return idTimestamp(id) }

// Stamp changes when a record changes. It is empty when the record is missing.
func (s *Store) Stamp(id string) string {
	fi, err := os.Stat(filepath.Join(s.dir, filepath.Base(id)+".jsonl"))
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d-%d", fi.ModTime().UnixNano(), fi.Size())
}

// List returns incident IDs, newest first.
func (s *Store) List() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		ids = append(ids, strings.TrimSuffix(e.Name(), ".jsonl"))
	}
	// Incident IDs embed a unix timestamp, so lexical order is chronological;
	// newest first matches the documented contract.
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	return ids, nil
}

// ReplayCollector serves recorded observations back to the pipeline, making
// replay and the benchmark run the exact same code path as live investigation.
type ReplayCollector struct {
	observations []model.Observation
}

var _ collect.Collector = (*ReplayCollector)(nil)

func NewReplayCollector(observations []model.Observation) *ReplayCollector {
	return &ReplayCollector{observations: observations}
}

func (r *ReplayCollector) ID() string { return "replay" }

func (r *ReplayCollector) Collect(_ context.Context, _ *collect.ScopePlan) ([]model.Observation, []model.SourceRef, error) {
	refs := make([]model.SourceRef, 0, len(r.observations))
	seen := make(map[string]bool)
	for _, o := range r.observations {
		if !seen[o.Source.Query] {
			seen[o.Source.Query] = true
			refs = append(refs, o.Source)
		}
	}
	return r.observations, refs, nil
}
