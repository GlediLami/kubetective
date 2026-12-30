package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
)

// incidentFilter picks records by exact values. Upper and lower case are the same.
type incidentFilter struct{ status, severity, cluster string }

func (f *incidentFilter) flags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.status, "status", "", "only incidents with this status (oomkilled, crashloopbackoff, ...)")
	cmd.Flags().StringVar(&f.severity, "severity", "", "only incidents with this severity: info | warning | high | critical")
	cmd.Flags().StringVar(&f.cluster, "cluster", "", "only incidents of this cluster id")
}

func (f *incidentFilter) apply(ctx context.Context, store *record.Store, ids []string) ([]string, error) {
	if f.severity != "" {
		switch model.Severity(strings.ToUpper(f.severity)) {
		case model.SevInfo, model.SevWarning, model.SevHigh, model.SevCritical:
		default:
			return nil, fmt.Errorf("unknown severity %q: want info, warning, high or critical", f.severity)
		}
	}
	if f.status == "" && f.severity == "" && f.cluster == "" {
		return ids, nil
	}
	var out []string
	for _, id := range ids {
		inc, err := store.Load(id)
		if err != nil || f.cluster != "" && !strings.EqualFold(inc.Meta.ClusterID, f.cluster) {
			continue
		}
		if f.status != "" || f.severity != "" {
			// A record holds facts, not a status. This version reads them again,
			// like the console does.
			res, err := replay(ctx, inc)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", id, err)
			}
			if res.Incident == nil || f.status != "" && !strings.EqualFold(res.Incident.Status, f.status) ||
				f.severity != "" && !strings.EqualFold(string(res.Incident.Severity), f.severity) {
				continue
			}
		}
		out = append(out, id)
	}
	return out, nil
}

// confirmFlags adds --dry-run, which is the default, and --yes.
func confirmFlags(cmd *cobra.Command, yes *bool) {
	cmd.Flags().Bool("dry-run", true, "only print what would be removed (this is the default)")
	cmd.Flags().BoolVar(yes, "yes", false, "really remove the records")
	cmd.MarkFlagsMutuallyExclusive("dry-run", "yes")
}

// remove deletes records, or only prints them.
func remove(w io.Writer, store *record.Store, ids []string, yes bool) error {
	var freed int64
	for _, id := range ids {
		size, err := store.Size(id)
		if err != nil {
			return fmt.Errorf("incident %q: %w", id, err)
		}
		verb := "would remove"
		if yes {
			if err := store.Remove(id); err != nil {
				return fmt.Errorf("incident %q: %w", id, err)
			}
			verb = "removed"
		}
		freed += size
		fmt.Fprintf(w, "%s %s\n", verb, id)
	}
	kb := (freed + 1023) / 1024
	if yes {
		fmt.Fprintf(w, "%d record(s) removed, %d KB freed\n", len(ids), kb)
	} else {
		fmt.Fprintf(w, "%d record(s), %d KB. Nothing was removed. Add --yes to remove them\n", len(ids), kb)
	}
	return nil
}

func newIncidentsRmCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "rm <incident-id>...",
		Short: "Remove single records",
		Long: `Removes records from the incident store. Without --yes it only prints them.
All ids are checked first: if one does not exist, nothing is removed.`,
		Example: `  kubetective incidents rm incident-1786145202-checkout --yes`,
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store := record.NewDefaultStore()
			var ids []string
			seen := map[string]bool{}
			for _, id := range args {
				id = strings.TrimSuffix(id, ".jsonl")
				if _, err := store.Size(id); err != nil {
					return fmt.Errorf("incident %q: %w", id, err)
				}
				if !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
			return remove(cmd.OutOrStdout(), store, ids, yes)
		},
	}
	confirmFlags(cmd, &yes)
	return cmd
}

func newIncidentsPruneCmd() *cobra.Command {
	var (
		yes       bool
		olderThan string
		keep      int
	)
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Remove old records",
		Long: `Removes records that are older than a time, or all but the newest. Without
--yes it only prints them. Files with another name than incident-<time>-<name>
are never touched.`,
		Example: `  kubetective incidents prune --older-than 30d
  kubetective incidents prune --keep 200 --yes`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			store := record.NewDefaultStore()
			var before time.Time
			if cmd.Flags().Changed("older-than") {
				age, err := parseAge(olderThan)
				if err != nil {
					return fmt.Errorf("invalid --older-than: %w", err)
				}
				before = time.Now().Add(-age)
			} else if keep < 0 {
				return fmt.Errorf("--keep cannot be negative")
			}
			ids, err := store.Old(before, keep)
			if err != nil {
				return err
			}
			if len(ids) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "nothing to remove")
				return nil
			}
			return remove(cmd.OutOrStdout(), store, ids, yes)
		},
	}
	cmd.Flags().StringVar(&olderThan, "older-than", "", "remove records older than this (30d, 2w, 12h)")
	cmd.Flags().IntVar(&keep, "keep", 0, "remove all but the newest N records")
	cmd.MarkFlagsMutuallyExclusive("older-than", "keep")
	cmd.MarkFlagsOneRequired("older-than", "keep")
	confirmFlags(cmd, &yes)
	return cmd
}

// parseAge reads a duration that can also be in days (d) or weeks (w).
func parseAge(s string) (time.Duration, error) {
	var d time.Duration
	var err error
	unit := map[byte]time.Duration{'d': 24 * time.Hour, 'w': 7 * 24 * time.Hour}
	if n := len(s); n > 1 && unit[s[n-1]] > 0 {
		var v int
		if v, err = strconv.Atoi(s[:n-1]); err == nil && v > int(36500*24*time.Hour/unit[s[n-1]]) {
			err = fmt.Errorf("%q is too long", s)
		}
		d = time.Duration(v) * unit[s[n-1]]
	} else {
		d, err = time.ParseDuration(s)
	}
	if err != nil {
		return 0, fmt.Errorf("want a time like 30d, 2w or 12h: %w", err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%q is not longer than zero", s)
	}
	return d, nil
}
