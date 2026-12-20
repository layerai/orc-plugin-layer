package metrics

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/layerai/layer-go/api"
)

func date(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}

	return t
}

func TestSpansCoverTheHalfOpenPeriodInWholeDaysOf31AtMost(t *testing.T) {
	now := date("2026-12-20").Add(12 * time.Hour)

	got := Spans(date("2026-10-01"), date("2026-12-01"), now)
	want := []Span{
		{date("2026-10-01"), date("2026-10-31")},
		{date("2026-11-01"), date("2026-11-30")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("spans = %v, want %v", got, want)
	}
}

func TestSpansStopAtTodayInTheLatestTimeZoneAndAtLayersHistory(t *testing.T) {
	now := date("2026-12-20").Add(12 * time.Hour) // 02:00 on Dec 21 in UTC+14

	got := Spans(date("2026-12-15"), date("2027-01-10"), now)
	if want := []Span{{date("2026-12-15"), date("2026-12-21")}}; !reflect.DeepEqual(got, want) {
		t.Errorf("a period into the future = %v, want %v", got, want)
	}

	got = Spans(date("2023-01-01"), date("2023-12-01"), now)
	if len(got) == 0 || !got[0].Since.Equal(date("2023-11-21")) {
		t.Errorf("a period past the history starts at %v, want 2023-11-21", got)
	}

	if got := Spans(date("2020-01-01"), date("2020-02-01"), now); len(got) != 0 {
		t.Errorf("a period wholly before the history = %v, want none", got)
	}
}

func result(t *testing.T, name string, day string, values string) api.ChannelExportDayOutput {
	t.Helper()

	// The code is the one the name ends with, as Layer answers it.
	code := "E-ffffffff"
	if c := codeSuffix.FindStringSubmatch(name); c != nil {
		code = c[1]
	}

	var r api.ChannelExportDayOutput
	raw := `{"channel_export_id": "` + uuid.NewString() + `", "code": "` + code + `", "name": "` + name +
		`", "external_id": "120210001", "day": "` + day + `", "currency": "USD", "values": ` + values + `}`
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatal(err)
	}

	return r
}

func TestRowsMatchTheNamesOrcAskedAboutWithOrWithoutLayersCode(t *testing.T) {
	out := api.ListChannelExportResultsOutput{
		Metrics: []api.ResultMetricOutput{
			{Name: "spend", Unit: "currency", Additive: true},
			{Name: "impressions", Unit: "count", Additive: true},
			{Name: "frequency", Unit: "count", Additive: false},
		},
		Results: []api.ChannelExportDayOutput{
			result(t, "poster_en_v2 [E-1a2b3c4d]", "2026-12-03", `{"spend": 12.34, "impressions": 4810, "frequency": 1.2}`),
			result(t, "poster_de_v1 [E-9f3c0000]", "2026-12-03", `{"spend": 1, "impressions": 10}`),
			result(t, "Someone else's ad [E-00000000]", "2026-12-03", `{"spend": 5}`),
		},
	}

	rows, skipped, err := Rows(out, []string{"poster_en_v2 [E-1a2b3c4d]", "Poster_DE_v1"})
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want the two asked about", rows)
	}
	if rows[0].Name != "poster_en_v2 [E-1a2b3c4d]" || rows[1].Name != "Poster_DE_v1" {
		t.Errorf("names = %q, %q; want the names as orc asked", rows[0].Name, rows[1].Name)
	}
	if want := map[string]float64{"spend": 12.34, "impressions": 4810}; !reflect.DeepEqual(rows[0].Metrics, want) {
		t.Errorf("metrics = %v, want %v", rows[0].Metrics, want)
	}
	if !rows[0].Start.Equal(date("2026-12-03")) || !rows[0].End.Equal(date("2026-12-04")) {
		t.Errorf("period = %v to %v, want the day", rows[0].Start, rows[0].End)
	}
	if rows[0].Dimensions["currency"] != "USD" || rows[0].Dimensions["ad"] != "120210001" {
		t.Errorf("dimensions = %v", rows[0].Dimensions)
	}
	if rows[0].ExternalID != out.Results[0].ChannelExportId.String() {
		t.Errorf("external ID = %q, want the channel export's", rows[0].ExternalID)
	}
	if !reflect.DeepEqual(skipped, []string{"frequency"}) {
		t.Errorf("skipped = %v, want the metric that cannot be summed", skipped)
	}
}

func TestRowsMatchTheCodeOfAnAliasWhateverTheResultIsNamed(t *testing.T) {
	renamed := result(t, "Cozy winter", "2026-12-03", `{"spend": 2.5}`)
	renamed.Code = "E-1A2B3C4D"
	out := api.ListChannelExportResultsOutput{
		Metrics: []api.ResultMetricOutput{{Name: "spend", Unit: "currency", Additive: true}},
		Results: []api.ChannelExportDayOutput{
			renamed,
			// Another export's result matches no alias of its code.
			result(t, "Cozy winter", "2026-12-03", `{"spend": 9}`),
		},
	}

	// orc keeps names in lower case.
	rows, _, err := Rows(out, []string{"poster_en_v2", "poster_en_v2 [e-1a2b3c4d]"})
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 1 || rows[0].Name != "poster_en_v2 [e-1a2b3c4d]" || rows[0].Metrics["spend"] != 2.5 {
		t.Fatalf("rows = %+v, want the renamed result under the alias of its code", rows)
	}
}
