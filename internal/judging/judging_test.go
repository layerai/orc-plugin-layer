package judging_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/layerai/orc-plugin-layer/internal/inference"
	"github.com/layerai/orc-plugin-layer/internal/judging"
)

var (
	brandID  = uuid.MustParse("aaaaaaaa-0000-0000-0000-000000000001")
	hornsID  = uuid.MustParse("aaaaaaaa-0000-0000-0000-000000000002")
	policyID = uuid.MustParse("aaaaaaaa-0000-0000-0000-000000000003")
	dupeID   = uuid.MustParse("aaaaaaaa-0000-0000-0000-000000000004")
)

func threshold(n int) *int { return &n }

var rules = []judging.Rule{
	{ID: brandID, Name: "brand", Threshold: threshold(70)},
	{ID: hornsID, Name: "Yeti has two horns", Threshold: threshold(60)},
	{ID: policyID, Name: "test.ad_policy"},
	{ID: dupeID, Name: "Yeti has two horns"},
}

func TestPick(t *testing.T) {
	cases := []struct {
		name, test string
		configured map[string]string
		want       uuid.UUID
		err        string
	}{
		{"named like the test", "test.brand", nil, brandID, ""},
		{"named with the prefix", "test.ad_policy", nil, policyID, ""},
		{"configured by ID", "test.yeti_horns", map[string]string{"test.yeti_horns": hornsID.String()}, hornsID, ""},
		{"configured without the prefix", "test.yeti_horns", map[string]string{"yeti_horns": hornsID.String()}, hornsID, ""},
		{"configured by an ambiguous name", "test.yeti_horns", map[string]string{"test.yeti_horns": "Yeti has two horns"}, uuid.Nil, "2 rules have that name"},
		{"configured rule not in force", "test.brand", map[string]string{"test.brand": uuid.NewString()}, uuid.Nil, "not a scoring rule in force"},
		{"no rule", "test.yeti_horns", nil, uuid.Nil, `name a rule "yeti_horns" in the Layer app`},
	}

	for _, c := range cases {
		rule, err := judging.Pick(c.test, c.configured, rules)
		if c.err != "" {
			var inputErr *inference.InputError
			if err == nil || !strings.Contains(err.Error(), c.err) || !errors.As(err, &inputErr) {
				t.Errorf("%s: err = %v, want an input error containing %q", c.name, err, c.err)
			}
			continue
		}
		if err != nil || rule.ID != c.want {
			t.Errorf("%s: rule = %v, %v; want %s", c.name, rule.ID, err, c.want)
		}
	}
}

func TestPassScore(t *testing.T) {
	if n, err := judging.PassScore(rules[0], threshold(10)); err != nil || n != 70 {
		t.Errorf("the rule's threshold should win: %d, %v", n, err)
	}
	if n, err := judging.PassScore(rules[2], threshold(55)); err != nil || n != 55 {
		t.Errorf("config.min_score should fill in: %d, %v", n, err)
	}
	if _, err := judging.PassScore(rules[2], nil); err == nil || !strings.Contains(err.Error(), "has no threshold") {
		t.Errorf("want a missing threshold error, got %v", err)
	}
}

func TestJobRoundTrips(t *testing.T) {
	job := judging.Job{Run: uuid.New(), Rule: brandID, PassScore: 70}

	got, err := judging.ParseJob(job.String())
	if err != nil || got != job {
		t.Fatalf("ParseJob(%q) = %+v, %v", job.String(), got, err)
	}
	if _, err := judging.ParseJob("inference-123"); err == nil {
		t.Error("a job that is not a scoring job parsed")
	}
}

func TestDecide(t *testing.T) {
	job := judging.Job{Run: uuid.New(), Rule: brandID, PassScore: 70}
	a, b := uuid.New(), uuid.New()

	scores := []judging.Score{
		{File: a, Rule: brandID, Score: 82, Rationale: "palette and logo match"},
		{File: b, Rule: brandID, Score: 64, Rationale: "logo too small"},
		{File: b, Rule: hornsID, Score: 99},
	}

	v, err := judging.Decide(job, []uuid.UUID{a, b}, scores)
	if err != nil {
		t.Fatal(err)
	}
	if v.Pass || v.Score != 64 || len(v.Reasons) != 2 || v.Reasons[1] != "file 2 scored 64 (passes at 70): logo too small" {
		t.Errorf("verdict = %+v", v)
	}

	if v, _ := judging.Decide(job, []uuid.UUID{a}, scores); !v.Pass || v.Score != 82 {
		t.Errorf("one passing file: %+v", v)
	}
	if _, err := judging.Decide(job, []uuid.UUID{uuid.New()}, scores); err == nil {
		t.Error("a file without a score was not reported")
	}
}

func TestJudgeable(t *testing.T) {
	for mediaType, want := range map[string]bool{"image/png": true, "video/mp4": true, "model/gltf-binary": true, "audio/mpeg": false, "application/json": false} {
		if got := judging.Judgeable(mediaType); got != want {
			t.Errorf("Judgeable(%s) = %v, want %v", mediaType, got, want)
		}
	}
}
