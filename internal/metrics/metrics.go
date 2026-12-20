// Package metrics turns Layer's daily results of channel exports into orc
// metrics rows: one row per channel export per day it delivered, under the
// name orc issued for it, with Layer's metrics passed through by name.
//
// Layer names each metric once for every channel (spend, impressions, clicks,
// installs, video_views...) and says whether it can be summed, so the plugin
// maps no field by hand: a metric Layer adds later reaches orc unchanged.
package metrics

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/layerai/layer-go/api"
)

// MaxSpanDays is the most days one read of Layer's results covers.
const MaxSpanDays = 31

// HistoryMonths is how far back Layer reads results: Meta keeps 37 months.
const HistoryMonths = 37

// SettleDays is how many days Meta keeps revising: each import reads them
// again.
const SettleDays = 7

// latestUTCOffset is how far ahead of UTC a time zone runs. Layer answers
// days up to today in the latest one, so an ad account ahead of UTC can read
// its own today.
const latestUTCOffset = 14 * time.Hour

// codeSuffix is the code Layer appends to the name of an ad a channel export
// makes, so a retried create finds the ad. orc keeps names in lower case, so
// it matches either case.
var codeSuffix = regexp.MustCompile(`(?i) \[(E-[0-9a-f]{8})\]$`)

// Span is a read of Layer's results: Since to Until, both included.
type Span struct {
	Since, Until time.Time
}

// Spans splits orc's half-open period [start, end) into reads Layer answers:
// whole days, MaxSpanDays at most each, oldest first, none past today in the
// latest time zone or older than Layer keeps. A period wholly outside that
// has none.
func Spans(start, end, now time.Time) []Span {
	since := day(start)
	until := day(end.Add(-time.Nanosecond))

	today := day(now.UTC().Add(latestUTCOffset))
	if until.After(today) {
		until = today
	}
	if floor := monthsBefore(today, HistoryMonths); since.Before(floor) {
		since = floor
	}

	var spans []Span
	for s := since; !s.After(until); {
		u := s.AddDate(0, 0, MaxSpanDays-1)
		if u.After(until) {
			u = until
		}
		spans = append(spans, Span{Since: s, Until: u})
		s = u.AddDate(0, 0, 1)
	}

	return spans
}

// Row is one orc metrics row, by the fields of sdk.MetricsRow.
type Row struct {
	Name       string
	ExternalID string
	Start, End time.Time
	Dimensions map[string]string
	Metrics    map[string]float64
}

// Rows maps Layer's results to the rows of the names orc asked about. A
// result matches a name by its name, by its channel export's code at the end
// of a name (the alias orc keeps of what it published, whatever the network
// calls the ad), or by its name without the code, which is the creative name
// orc sent. Results of other names, such as ads Layer published for someone
// else, are left out. It also returns the metrics left out because they
// cannot be summed.
func Rows(out api.ListChannelExportResultsOutput, names []string) ([]Row, []string, error) {
	w := wanted{names: make(map[string]string, len(names)), codes: map[string]string{}}
	for _, n := range names {
		w.names[key(n)] = n
		if c := codeSuffix.FindStringSubmatch(n); c != nil {
			w.codes[key(c[1])] = n
		}
	}

	keep := map[string]bool{}
	var skipped []string
	for _, m := range out.Metrics {
		if m.Additive {
			keep[m.Name] = true
		} else {
			skipped = append(skipped, m.Name)
		}
	}

	var rows []Row
	for _, r := range out.Results {
		name, ok := w.match(r.Name, r.Code)
		if !ok {
			continue
		}

		values := make(map[string]float64, len(r.Values))
		for metric, v := range r.Values {
			if !keep[metric] {
				continue
			}
			f, err := number(v)
			if err != nil {
				return nil, nil, fmt.Errorf("channel export %s on %s: %s: %w", r.ChannelExportId, r.Day, metric, err)
			}
			values[metric] = f
		}

		start := r.Day.UTC()
		rows = append(rows, Row{
			Name:       name,
			ExternalID: r.ChannelExportId.String(),
			Start:      start,
			End:        start.AddDate(0, 0, 1),
			Dimensions: map[string]string{"ad": r.ExternalId, "currency": r.Currency},
			Metrics:    values,
		})
	}

	return rows, skipped, nil
}

// wanted holds the names orc asked about, by key and by the code they end
// with.
type wanted struct {
	names, codes map[string]string
}

// match finds the name orc asked about that a result is: by its name, its
// code, or its name without the code.
func (w wanted) match(name, code string) (string, bool) {
	if n, ok := w.names[key(name)]; ok {
		return n, true
	}
	if n, ok := w.codes[key(code)]; ok && code != "" {
		return n, true
	}
	if n, ok := w.names[key(codeSuffix.ReplaceAllString(name, ""))]; ok {
		return n, true
	}

	return "", false
}

// key is how orc compares names: case and surrounding spaces aside.
func key(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func number(v api.ChannelExportDayOutput_Values_AdditionalProperties) (float64, error) {
	raw, err := v.MarshalJSON()
	if err != nil {
		return 0, err
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		return 0, fmt.Errorf("%s is not a number", raw)
	}

	return f, nil
}

func day(t time.Time) time.Time {
	y, m, d := t.UTC().Date()

	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// monthsBefore is the same day of the month months before, or that month's
// last day when it is shorter, as Layer counts its history.
func monthsBefore(t time.Time, months int) time.Time {
	y, m, d := t.Date()
	first := time.Date(y, m, 1, 0, 0, 0, 0, time.UTC).AddDate(0, -months, 0)
	last := first.AddDate(0, 1, -1).Day()

	return time.Date(first.Year(), first.Month(), min(d, last), 0, 0, 0, 0, time.UTC)
}
