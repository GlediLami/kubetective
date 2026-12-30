package changes

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// cursor holds the window too, so that the pages of one list belong together
// while time goes on.
type cursor struct {
	From      time.Time `json:"f"`
	To        time.Time `json:"t"`
	Around    time.Time `json:"a,omitzero"`
	Namespace string    `json:"n,omitempty"`
	Offset    int       `json:"o"`
}

func (c cursor) String() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

// ErrPage is returned for a cursor that List did not give.
var ErrPage = errors.New("this page does not exist. Use the value of next from the answer before, with the same options")

// window checks the options and returns the time to look at. A page brings its
// own.
func window(opt *Options) (cursor, error) {
	if opt.Limit == 0 {
		opt.Limit = DefaultLimit
	}
	if opt.Limit < 0 || opt.Limit > MaxLimit {
		return cursor{}, fmt.Errorf("the limit must be between 1 and %d", MaxLimit)
	}
	if opt.Page != "" {
		var c cursor
		b, err := base64.RawURLEncoding.DecodeString(opt.Page)
		if err != nil || json.Unmarshal(b, &c) != nil || c.Offset < 0 || !c.From.Before(c.To) || c.To.Sub(c.From) > 2*MaxSince {
			return cursor{}, ErrPage
		}
		if opt.Namespace != "" && opt.Namespace != c.Namespace {
			return cursor{}, ErrPage
		}
		opt.Namespace = c.Namespace
		return c, nil
	}
	if opt.Since < 0 || opt.Since > MaxSince {
		return cursor{}, fmt.Errorf("since must be between 0 and %d days", int(MaxSince.Hours()/24))
	}
	if opt.Around.IsZero() {
		if opt.Since == 0 {
			opt.Since = DefaultSince
		}
		return cursor{From: opt.Now.Add(-opt.Since), To: opt.Now}, nil
	}
	if opt.Around.After(opt.Now) {
		return cursor{}, errors.New("around is in the future")
	}
	if opt.Now.Sub(opt.Around) > MaxSince {
		return cursor{}, fmt.Errorf("around is more than %d days ago", int(MaxSince.Hours()/24))
	}
	if opt.Since == 0 {
		opt.Since = DefaultAround
	}
	to := opt.Around.Add(opt.Since)
	if to.After(opt.Now) {
		to = opt.Now
	}
	return cursor{From: opt.Around.Add(-opt.Since), To: to, Around: opt.Around}, nil
}

// ParseTime reads the time of --around. Without a zone it is UTC, like every time
// that KubeTective prints. A time without a day is the last one that has passed.
func ParseTime(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), " UTC"))
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02 15:04:05", "2006-01-02T15:04"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	if t, err := time.Parse("15:04", s); err == nil {
		n := now.UTC()
		at := time.Date(n.Year(), n.Month(), n.Day(), t.Hour(), t.Minute(), 0, 0, time.UTC)
		if at.After(n) {
			at = at.AddDate(0, 0, -1)
		}
		return at, nil
	}
	return time.Time{}, fmt.Errorf("%q is no time. Use 14:05, 2026-10-01 14:05 (both UTC) or 2026-10-01T14:05:00+02:00", s)
}

// Check reports options that List would refuse, without a cluster.
func (o Options) Check() error {
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	_, err := window(&o)
	return err
}
