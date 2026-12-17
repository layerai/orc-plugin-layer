package trends_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/layerai/layer-go/api"
	"github.com/oapi-codegen/nullable"

	"github.com/layerai/orc-plugin-layer/internal/inference"
	"github.com/layerai/orc-plugin-layer/internal/trends"
)

func TestParse(t *testing.T) {
	cases := []struct {
		source string
		want   trends.Query
		err    string
	}{
		{"layer://trends", trends.Query{Type: api.TrendTypeCreative, Limit: 25}, ""},
		{"layer://trends/top", trends.Query{Type: api.TrendTypeTop, Limit: 25}, ""},
		{"layer://trends/top/tiktok?limit=10", trends.Query{Type: api.TrendTypeTop, Source: "tiktok", Limit: 10}, ""},
		{"layer://trends?search=winter%20festival", trends.Query{Type: api.TrendTypeCreative, Search: "winter festival", Limit: 25}, ""},
		{"layer://styles", trends.Query{}, "resolves layer://trends sources only"},
		{"layer://trends/creative", trends.Query{}, "layer://trends/top/<board>"},
		{"layer://trends?limit=500", trends.Query{}, "from 1 to 100"},
		{"layer://trends?sort=new", trends.Query{}, "unknown parameter sort"},
	}

	for _, c := range cases {
		got, err := trends.Parse(c.source)
		if c.err != "" {
			var inputErr *inference.InputError
			if err == nil || !strings.Contains(err.Error(), c.err) || !errors.As(err, &inputErr) {
				t.Errorf("Parse(%s) error = %v, want an input error with %q", c.source, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("Parse(%s) = %+v, %v; want %+v", c.source, got, err, c.want)
		}
	}
}

// A snapshot keeps what describes a trend and leaves out what moves on its
// own, so a board refresh that only reorders trends changes nothing.
func TestSnapshotLeavesOutRanks(t *testing.T) {
	id := uuid.MustParse("8a1f0000-0000-0000-0000-000000000001")
	tags := []string{"snow", "co-op"}
	summary := func(rank, matches int) api.TrendSummary {
		return api.TrendSummary{
			TrendId: id, Type: api.TrendTypeTop, Title: "Snow forts", Summary: "Players build forts together.",
			Tags: &tags, Source: nullable.NewNullableWithValue("tiktok"),
			Rank: nullable.NewNullableWithValue(rank), MatchCount: matches, CreatedAt: time.Now(),
		}
	}

	first, _ := json.Marshal(trends.Snapshot([]api.TrendSummary{summary(3, 10)}))
	second, _ := json.Marshal(trends.Snapshot([]api.TrendSummary{summary(1, 40)}))

	want := `[{"id":"8a1f0000-0000-0000-0000-000000000001","type":"top","board":"tiktok","title":"Snow forts","summary":"Players build forts together.","tags":["snow","co-op"]}]`
	if string(first) != want || string(second) != want {
		t.Errorf("snapshots:\n%s\n%s\nwant %s", first, second, want)
	}

	// Nor does a board that reorders its trends.
	other := summary(2, 0)
	other.TrendId, other.Title = uuid.MustParse("0b000000-0000-0000-0000-000000000002"), "Ice slides"
	a, _ := json.Marshal(trends.Snapshot([]api.TrendSummary{summary(1, 0), other}))
	b, _ := json.Marshal(trends.Snapshot([]api.TrendSummary{other, summary(1, 0)}))
	if string(a) != string(b) {
		t.Errorf("a reorder changes the snapshot:\n%s\n%s", a, b)
	}
}
