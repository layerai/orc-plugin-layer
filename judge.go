//go:build wasip1

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	layer "github.com/layerai/layer-go"
	"github.com/layerai/layer-go/api"
	"github.com/layerai/orc/sdk"

	"github.com/layerai/orc-plugin-layer/internal/inference"
	"github.com/layerai/orc-plugin-layer/internal/judging"
)

// judge judges orc test cases with Layer's output scoring rules. Submit
// uploads the case's files and starts a scoring run against the test's rule;
// Poll reads the run's scores.
type judge struct{}

// judgeConfig is the config only judging reads.
type judgeConfig struct {
	rules    map[string]string
	project  *uuid.UUID
	minScore *int
}

func readJudgeConfig() (judgeConfig, error) {
	var jc judgeConfig

	if v, ok := sdk.Config("rules"); ok && v != "" {
		if err := json.Unmarshal([]byte(v), &jc.rules); err != nil {
			return jc, sdk.Errorf(sdk.CodeInvalidInput, "config.rules must map test names to scoring rule IDs or names: %v", err)
		}
	}
	if v, ok := sdk.Config("project"); ok && v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			return jc, sdk.Errorf(sdk.CodeInvalidInput, "config.project must be a Layer project ID, got %q", v)
		}
		jc.project = &id
	}
	if v, ok := sdk.Config("min_score"); ok && v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 100 {
			return jc, sdk.Errorf(sdk.CodeInvalidInput, "config.min_score must be a whole number from 0 to 100, got %q", v)
		}
		jc.minScore = &n
	}

	return jc, nil
}

func (judge) Submit(req sdk.JudgeRequest) (*sdk.JudgeSubmission, error) {
	ctx := context.Background()

	cfg, err := config()
	if err != nil {
		return nil, err
	}
	jc, err := readJudgeConfig()
	if err != nil {
		return nil, err
	}
	c, err := client(cfg)
	if err != nil {
		return nil, err
	}

	var files []inference.File
	for _, f := range req.Output.Files {
		if judging.Judgeable(f.MediaType) {
			files = append(files, inference.File{Ref: f.Ref, Size: f.Size, MediaType: f.MediaType})
		}
	}
	if len(files) == 0 {
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "%s has no file Layer can score: it scores images, video and 3D", req.Output.Node)
	}

	rules, err := scoringRules(ctx, c, cfg, jc)
	if err != nil {
		return nil, protocolError(err)
	}
	rule, err := judging.Pick(req.Test.Name, jc.rules, rules)
	if err != nil {
		return nil, protocolError(err)
	}
	passScore, err := judging.PassScore(rule, jc.minScore)
	if err != nil {
		return nil, protocolError(err)
	}

	upload := uploader(ctx, c, cfg)
	ids := make([]uuid.UUID, 0, len(files))
	for _, f := range files {
		id, err := upload(f)
		if err != nil {
			return nil, protocolError(err)
		}
		ids = append(ids, id)
	}

	body := api.ScoreFilesJSONRequestBody{FileIds: ids, RuleIds: &[]uuid.UUID{rule.ID}}
	if jc.project != nil {
		body.ProjectId = nullable.NewNullableWithValue(*jc.project)
	}

	key := scoreKey(req.Case, body)
	resp, err := c.API.ScoreFilesWithResponse(ctx, cfg.Workspace, &api.ScoreFilesParams{IdempotencyKey: &key}, body)
	if err != nil {
		return nil, protocolError(err)
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return nil, protocolError(err)
	}

	run, err := resp.JSON202.ScoringRunId.Get()
	if err != nil {
		return nil, sdk.Errorf(sdk.CodeInvalidInput, "Layer queued no scoring for %s: scoring rule %q is not in force for this workspace or project", req.Case, rule.Name)
	}

	sdk.Log("info", fmt.Sprintf("%s: scoring %d files against %q, scoring run %s", req.Case, len(ids), rule.Name, run))

	return &sdk.JudgeSubmission{Job: judging.Job{Run: run, Rule: rule.ID, PassScore: passScore}.String()}, nil
}

func (judge) Poll(raw string) (*sdk.JudgeStatus, error) {
	ctx := context.Background()

	job, err := judging.ParseJob(raw)
	if err != nil {
		return nil, sdk.Errorf(sdk.CodeNotFound, "%v", err)
	}

	cfg, err := config()
	if err != nil {
		return nil, err
	}
	c, err := client(cfg)
	if err != nil {
		return nil, err
	}

	resp, err := c.API.GetScoringRunWithResponse(ctx, cfg.Workspace, job.Run)
	if err != nil {
		return nil, protocolError(err)
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return nil, protocolError(err)
	}
	run := resp.JSON200

	switch run.Status {
	case api.ScoringRunStatusComplete:
	case api.ScoringRunStatusFailed:
		code, _ := run.ErrorCode.Get()
		message, _ := run.Error.Get()
		return nil, sdk.Errorf(sdk.CodeRejected, "scoring run %s failed: %s %s", job.Run, code, message)
	default:
		pollAfter := 2000
		if seconds, err := run.PollIntervalSeconds.Get(); err == nil && seconds > 0 {
			pollAfter = seconds * 1000
		}
		return sdk.Judging(pollAfter), nil
	}

	var files []uuid.UUID
	if run.FileIds != nil {
		files = *run.FileIds
	}
	scored, _ := run.Scores.Get()
	scores := make([]judging.Score, 0, len(scored))
	for _, s := range scored {
		score := judging.Score{File: s.FileId, Rule: s.RuleId, Score: s.Score}
		if s.Rationale != nil {
			score.Rationale = *s.Rationale
		}
		scores = append(scores, score)
	}

	v, err := judging.Decide(job, files, scores)
	if err != nil {
		return nil, sdk.Errorf(sdk.CodeRejected, "%v", err)
	}

	return sdk.Judged(sdk.Verdict{Pass: v.Pass, Score: &v.Score, Reasons: v.Reasons}), nil
}

// Cancel does nothing: Layer's API cannot cancel a scoring run, and an
// unwanted one only records scores.
func (judge) Cancel(string) error {
	return nil
}

// scoringRules lists the rules in force for the workspace, and the project
// when config.project names one.
func scoringRules(ctx context.Context, c *layer.Client, cfg inference.Config, jc judgeConfig) ([]judging.Rule, error) {
	resp, err := c.API.ListScoringRulesWithResponse(ctx, cfg.Workspace, &api.ListScoringRulesParams{ProjectId: jc.project})
	if err != nil {
		return nil, err
	}
	if err := layer.CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		return nil, err
	}

	rules := make([]judging.Rule, 0, len(resp.JSON200.Rules))
	for _, r := range resp.JSON200.Rules {
		rule := judging.Rule{ID: r.RuleId, Name: r.Name}
		if threshold, err := r.Threshold.Get(); err == nil {
			rule.Threshold = &threshold
		}
		rules = append(rules, rule)
	}

	return rules, nil
}

// scoreKey names one scoring request, so a retried submit returns the first
// run instead of paying for another.
func scoreKey(c string, body api.ScoreFilesJSONRequestBody) string {
	data, _ := json.Marshal(body)
	sum := sha256.Sum256(append([]byte(c+"\n"), data...))

	return "orc-judge-" + hex.EncodeToString(sum[:16])
}
