// Package trends turns Layer's trends into feed snapshots: it reads a
// layer://trends source, and keeps of each trend what an asset can build
// from. It builds and tests natively.
//
//	layer://trends                    creative trends, distilled from UA video ads
//	layer://trends/top                trends charting on any public board
//	layer://trends/top/tiktok         trends charting on one board
//	layer://trends?search=winter      either kind, narrowed by a full-text search
//	layer://trends?limit=50           at most 50 trends; 25 by default, 100 at most
package trends

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/layerai/layer-go/api"

	"github.com/layerai/orc-plugin-layer/internal/inference"
)

// Scheme is the scheme the plugin resolves.
const Scheme = "layer://"

const (
	defaultLimit = 25
	maxLimit     = 100
)

// Query is what a source asks Layer for.
type Query struct {
	Type   api.TrendType
	Source string
	Search string
	Limit  int
}

// Parse reads a layer://trends source.
func Parse(source string) (Query, error) {
	rest, ok := strings.CutPrefix(source, Scheme)
	if !ok {
		return Query{}, inputErrorf("%s is not a %s source", source, Scheme)
	}

	u, err := url.Parse("//" + rest)
	if err != nil {
		return Query{}, inputErrorf("%s: %v", source, err)
	}
	if u.Host != "trends" {
		return Query{}, inputErrorf("%s: the Layer plugin resolves layer://trends sources only", source)
	}

	q := Query{Type: api.TrendTypeCreative, Limit: defaultLimit}

	switch path := strings.Split(strings.Trim(u.Path, "/"), "/"); {
	case path[0] == "":
	case path[0] == "top" && len(path) <= 2:
		q.Type = api.TrendTypeTop
		if len(path) == 2 {
			q.Source = path[1]
		}
	default:
		return Query{}, inputErrorf("%s: name creative trends as layer://trends, and board trends as layer://trends/top or layer://trends/top/<board>", source)
	}

	for key, values := range u.Query() {
		value := values[len(values)-1]
		switch key {
		case "search":
			q.Search = value
		case "limit":
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > maxLimit {
				return Query{}, inputErrorf("%s: limit must be a number from 1 to %d", source, maxLimit)
			}
			q.Limit = n
		default:
			return Query{}, inputErrorf("%s: unknown parameter %s (use search or limit)", source, key)
		}
	}

	return q, nil
}

// Params is the first page's request.
func (q Query) Params() *api.ListTrendsParams {
	p := &api.ListTrendsParams{Type: &q.Type, Limit: &q.Limit}
	if q.Source != "" {
		p.Source = &q.Source
	}
	if q.Search != "" {
		p.Search = &q.Search
	}

	return p
}

// Trend is one item of a snapshot. It keeps what describes the trend and
// leaves out what moves on its own, such as ranks and match counts, so a
// snapshot changes when a trend does, not every time Layer refreshes a
// board. ID is the trend's Layer ID, which feed.trends#<id> selects.
type Trend struct {
	ID        string   `json:"id"`
	Type      string   `json:"type"`
	Board     string   `json:"board,omitempty"`
	Title     string   `json:"title"`
	Summary   string   `json:"summary,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Genres    []string `json:"genres,omitempty"`
	Countries []string `json:"countries,omitempty"`
}

// Snapshot keeps each trend's lasting fields, sorted by ID: which trends
// make a board's top is news, the order they hold within it is not.
func Snapshot(summaries []api.TrendSummary) []Trend {
	out := make([]Trend, 0, len(summaries))
	for _, s := range summaries {
		t := Trend{
			ID:        s.TrendId.String(),
			Type:      string(s.Type),
			Title:     s.Title,
			Summary:   s.Summary,
			Tags:      deref(s.Tags),
			Genres:    deref(s.Genres),
			Countries: deref(s.Countries),
		}
		if board, err := s.Source.Get(); err == nil {
			t.Board = board
		}
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b Trend) int { return strings.Compare(a.ID, b.ID) })

	return out
}

func deref(s *[]string) []string {
	if s == nil {
		return nil
	}

	return *s
}

// String describes a query in messages.
func (q Query) String() string {
	s := string(q.Type) + " trends"
	if q.Source != "" {
		s += " on " + q.Source
	}
	if q.Search != "" {
		s += fmt.Sprintf(" matching %q", q.Search)
	}

	return s
}

func inputErrorf(format string, args ...any) error {
	return &inference.InputError{Err: fmt.Errorf(format, args...)}
}
