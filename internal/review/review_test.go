package review

import (
	"testing"

	"github.com/google/uuid"
)

var (
	run     = uuid.MustParse("33333333-3333-3333-3333-000000000001")
	session = uuid.MustParse("55555555-5555-5555-5555-555555555555")
	slot    = uuid.MustParse("77777777-7777-7777-7777-000000000001")
)

func TestJobsRoundTrip(t *testing.T) {
	for name, tc := range map[string]struct {
		job  string
		want Job
	}{
		"a plain run, as jobs were before reviews": {run.String(), Job{Kind: Run, Inference: run}},
		"a reviewed run":                 {ReviewedRunJob(run, session, "asset.hero/en"), Job{Kind: ReviewedRun, Inference: run, Session: session, Node: "asset.hero/en"}},
		"a reviewed run with no session": {ReviewedRunJob(run, uuid.Nil, "asset.hero"), Job{Kind: ReviewedRun, Inference: run, Node: "asset.hero"}},
		"a slot":                         {SlotJob(slot), Job{Kind: Slot, Slot: slot}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Parse(tc.job)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("Parse(%q) = %+v, want %+v", tc.job, got, tc.want)
			}
		})
	}
}

func TestParseRefusesJobsItDidNotName(t *testing.T) {
	for _, job := range []string{"", "nope", "slot/nope", "review/" + run.String(), "review/" + run.String() + "/-/", "review/nope/-/asset.hero", "review/" + run.String() + "/nope/asset.hero"} {
		if got, err := Parse(job); err == nil {
			t.Errorf("Parse(%q) = %+v, want an error", job, got)
		}
	}
}

func TestSlotRefNamesTheNodeAndItsFiles(t *testing.T) {
	a, b := uuid.New(), uuid.New()

	ref := SlotRef("asset.hero", []uuid.UUID{a, b})
	if ref != SlotRef("asset.hero", []uuid.UUID{a, b}) {
		t.Error("the same files for the same node gave another ref")
	}
	for name, other := range map[string]string{
		"another node":  SlotRef("asset.logo", []uuid.UUID{a, b}),
		"other files":   SlotRef("asset.hero", []uuid.UUID{a}),
		"another order": SlotRef("asset.hero", []uuid.UUID{b, a}),
	} {
		if other == ref {
			t.Errorf("%s gave the same ref %s", name, ref)
		}
	}
	if len(ref) > 512 {
		t.Errorf("ref %q is longer than Layer keeps", ref)
	}
}
