// Package judging maps orc test cases to Layer's output scoring rules: which
// rule judges a test, what a scoring run's job looks like, and how its
// scores become a verdict. It builds and tests natively.
//
// A Layer scoring rule is a studio's own standard, judged by a vision model
// against the rule's prompt and reference images, scoring each file from 0 to
// 100. The plugin judges a test with one existing rule: the one config.rules
// names for it, or else the rule named like the test.
package judging

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/layerai/orc-plugin-layer/internal/inference"
)

// Rule is a scoring rule in force for the workspace or project.
type Rule struct {
	ID   uuid.UUID
	Name string

	// Threshold is the score below which the rule reads as a fail; nil
	// leaves its scores informational.
	Threshold *int
}

// Pick returns the rule that judges a test. configured maps test names
// (test.brand) to a rule ID or name; a test it does not list uses the rule
// named like the test, with or without its test. prefix.
func Pick(test string, configured map[string]string, rules []Rule) (Rule, error) {
	short := strings.TrimPrefix(test, "test.")

	if want, ok := configured[test]; ok {
		return find(rules, want, fmt.Sprintf("config.rules names %q for %s", want, test))
	}
	if want, ok := configured[short]; ok {
		return find(rules, want, fmt.Sprintf("config.rules names %q for %s", want, test))
	}

	var matches []Rule
	for _, r := range rules {
		if r.Name == test || r.Name == short {
			matches = append(matches, r)
		}
	}

	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return Rule{}, inputErrorf("no Layer scoring rule judges %s: name a rule %q in the Layer app, or map %s to a rule's ID under config.rules (rules in force: %s)", test, short, test, names(rules))
	}

	return Rule{}, inputErrorf("%d Layer scoring rules are named %q; map %s to one rule's ID under config.rules", len(matches), matches[0].Name, test)
}

func find(rules []Rule, want, context string) (Rule, error) {
	if id, err := uuid.Parse(want); err == nil {
		for _, r := range rules {
			if r.ID == id {
				return r, nil
			}
		}
		return Rule{}, inputErrorf("%s, which is not a scoring rule in force (rules in force: %s)", context, names(rules))
	}

	var matches []Rule
	for _, r := range rules {
		if r.Name == want {
			matches = append(matches, r)
		}
	}

	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return Rule{}, inputErrorf("%s, which is not a scoring rule in force (rules in force: %s)", context, names(rules))
	}

	return Rule{}, inputErrorf("%s, but %d rules have that name; use the rule's ID", context, len(matches))
}

func names(rules []Rule) string {
	if len(rules) == 0 {
		return "none"
	}

	out := make([]string, 0, len(rules))
	for _, r := range rules {
		out = append(out, fmt.Sprintf("%q", r.Name))
	}
	slices.Sort(out)

	return strings.Join(out, ", ")
}

// PassScore is the score a case must reach: the rule's threshold, or else
// minScore from config. Without either, a score cannot pass or fail.
func PassScore(rule Rule, minScore *int) (int, error) {
	if rule.Threshold != nil {
		return *rule.Threshold, nil
	}
	if minScore != nil {
		return *minScore, nil
	}

	return 0, inputErrorf("Layer scoring rule %q has no threshold, so its scores neither pass nor fail: set one in the Layer app, or set config.min_score", rule.Name)
}

// Judgeable reports whether Layer can score a file of this media type:
// images, video and 3D, not audio or text.
func Judgeable(mediaType string) bool {
	switch {
	case strings.HasPrefix(mediaType, "image/"), strings.HasPrefix(mediaType, "video/"), strings.HasPrefix(mediaType, "model/"):
		return true
	}

	return false
}

// ---- Jobs ----

// Job is a scoring run, the rule it scores against, and the score that
// passes. It carries everything a poll needs, since a plugin keeps no state
// between calls.
type Job struct {
	Run       uuid.UUID
	Rule      uuid.UUID
	PassScore int
}

func (j Job) String() string {
	return fmt.Sprintf("%s|%s|%d", j.Run, j.Rule, j.PassScore)
}

// ParseJob reads a job String wrote.
func ParseJob(s string) (Job, error) {
	parts := strings.Split(s, "|")
	if len(parts) != 3 {
		return Job{}, fmt.Errorf("job %q is not a Layer scoring job", s)
	}

	run, err1 := uuid.Parse(parts[0])
	rule, err2 := uuid.Parse(parts[1])
	pass, err3 := strconv.Atoi(parts[2])
	if err := errors.Join(err1, err2, err3); err != nil {
		return Job{}, fmt.Errorf("job %q is not a Layer scoring job: %w", s, err)
	}

	return Job{Run: run, Rule: rule, PassScore: pass}, nil
}

// ---- Verdicts ----

// Score is one file's score against a rule.
type Score struct {
	File      uuid.UUID
	Rule      uuid.UUID
	Score     int
	Rationale string
}

// Verdict is a case's answer: it passes when every file reaches the pass
// score, and its score is the lowest file's.
type Verdict struct {
	Pass    bool
	Score   float64
	Reasons []string
}

// Decide turns a completed run's scores into a verdict. Every file the run
// was asked to judge must have a score against the job's rule.
func Decide(job Job, files []uuid.UUID, scores []Score) (Verdict, error) {
	byFile := map[uuid.UUID]Score{}
	for _, s := range scores {
		if s.Rule == job.Rule {
			byFile[s.File] = s
		}
	}

	v := Verdict{Pass: true, Score: 100}
	for i, file := range files {
		s, ok := byFile[file]
		if !ok {
			return Verdict{}, fmt.Errorf("scoring run %s finished without a score for file %s", job.Run, file)
		}

		if s.Score < job.PassScore {
			v.Pass = false
		}
		v.Score = min(v.Score, float64(s.Score))

		reason := fmt.Sprintf("file %d scored %d (passes at %d)", i+1, s.Score, job.PassScore)
		if s.Rationale != "" {
			reason += ": " + s.Rationale
		}
		v.Reasons = append(v.Reasons, reason)
	}

	return v, nil
}

func inputErrorf(format string, args ...any) error {
	return &inference.InputError{Err: fmt.Errorf(format, args...)}
}
