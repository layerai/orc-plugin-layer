// Package e2e runs the plugin inside orc against a fake of Layer's API and of
// Google Cloud Storage: orc init, then orc build, then orc plan.
package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	workspace = "11111111-1111-1111-1111-111111111111"
	apiKey    = "pat_e2e"
)

// fakeLayer is Layer's API on 127.0.0.1 and storage and media on localhost,
// so they count as different hosts, as they do in production.
type fakeLayer struct {
	mu sync.Mutex

	api, storage *httptest.Server

	inferences []map[string]any
	estimates  int
	// rateLimited is how many runs to refuse with a 429 before taking one.
	rateLimited int
	sets        []map[string]any
	apiAuth     []string
	uploads     []upload
	polls       map[string]int

	scoreRequests []map[string]any
	runFiles      map[string][]any
	runRules      map[string][]any

	// files are uploads that named a sha256, by file ID; states are ORC
	// state documents by project and key.
	setReads  int
	files     map[string]*hashedFile
	states    map[string]*orcState
	mediaGets int

	// trends are what the trends endpoint lists, a page at a time;
	// trendQueries are the queries it got.
	trends       []map[string]any
	trendQueries []string

	// priorRuns are inferences made before the test, outside orc.
	priorRuns map[string]bool

	// resultSpans are the spans the daily results endpoint was asked for.
	resultSpans [][2]string

	// exports are the channel exports asked for, in order, each with its
	// idempotency key; retired are the IDs of those taken down.
	exports []map[string]any
	retired []string

	// slots are the slots opened, in order; sessions are the sessions made
	// for them.
	slots    []*fakeSlot
	sessions []map[string]any
}

// fakeSlot is a slot in Layer, where a person approves a file.
type fakeSlot struct {
	id, project, ref, label, session string
	status, filled, filledBy         string
	candidates                       []string
}

func (s *fakeSlot) json() map[string]any {
	candidates := []map[string]any{}
	for _, c := range s.candidates {
		candidates = append(candidates, map[string]any{"file_id": c, "added_by_id": nil, "created_at": "2026-12-22T00:00:00Z"})
	}
	var session, url, filled, filledBy any
	if s.session != "" {
		session, url = s.session, "https://layer.test/e2e/sessions/"+s.session
	}
	if s.filled != "" {
		filled, filledBy = s.filled, s.filledBy
	}

	return map[string]any{
		"id": s.id, "project_id": s.project, "session_id": session, "url": url, "label": s.label, "description": nil,
		"ref": s.ref, "mode": "approve", "status": s.status, "due_at": nil, "assignee_id": nil, "assignee_actor_id": nil,
		"candidates": candidates, "filled_file_id": filled, "filled_by_id": filledBy, "filled_at": nil,
		"canceled_by_id": nil, "canceled_at": nil, "created_by_id": nil,
		"created_at": "2026-12-22T00:00:00Z", "updated_at": "2026-12-22T00:00:00Z",
	}
}

// reviewer is the person who approves files in the tests.
const reviewer = "88888888-8888-8888-8888-888888888888"

// fill fills slot i with a file, as a person approving it in Layer does.
func (f *fakeLayer) fill(i int, file string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.slots[i].status, f.slots[i].filled, f.slots[i].filledBy = "filled", file, reviewer
}

func (f *fakeLayer) slot(id string) *fakeSlot {
	for _, s := range f.slots {
		if s.id == id {
			return s
		}
	}
	return nil
}

type hashedFile struct {
	sha256, project, contentType string
	body                         []byte
	ready                        bool
}

type orcState struct {
	body []byte
	etag int
}

// Scoring rules in force in the fake workspace, and what each scores every
// file.
const (
	brandRule = "55555555-5555-5555-5555-000000000001"
	hornsRule = "55555555-5555-5555-5555-000000000002"
)

var ruleScores = map[string]int{brandRule: 82, hornsRule: 57}

type upload struct {
	body          string
	contentLength int64
	auth          string
}

func newFake(t *testing.T) *fakeLayer {
	f := &fakeLayer{polls: map[string]int{}, runFiles: map[string][]any{}, runRules: map[string][]any{}, files: map[string]*hashedFile{}, states: map[string]*orcState{}}

	storage := http.NewServeMux()
	storage.HandleFunc("POST /upload/{file}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-resumable") != "start" {
			http.Error(w, "missing signed header", http.StatusForbidden)
			return
		}
		w.Header().Set("Location", f.storageURL()+"/session/"+r.PathValue("file"))
		w.WriteHeader(http.StatusCreated)
	})
	storage.HandleFunc("PUT /session/{file}", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.uploads = append(f.uploads, upload{body: string(body), contentLength: r.ContentLength, auth: r.Header.Get("Authorization")})
		// Layer hashes the bytes of an upload that named its sha256: a match
		// makes the file ready, a mismatch fails it.
		if file, ok := f.files[r.PathValue("file")]; ok {
			sum := sha256.Sum256(body)
			file.body, file.ready = body, hex.EncodeToString(sum[:]) == file.sha256
		}
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	storage.HandleFunc("GET /files/{file}", func(w http.ResponseWriter, r *http.Request) {
		// Layer's media host: public, so a request with a token is a leak.
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "media takes no token", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		file, ok := f.files[r.PathValue("file")]
		if !ok || !file.ready {
			http.NotFound(w, r)
			return
		}
		f.mediaGets++
		w.Header().Set("Content-Type", file.contentType)
		_, _ = w.Write(file.body)
	})
	storage.HandleFunc("GET /media/{id}", func(w http.ResponseWriter, r *http.Request) {
		// A real PNG, so orc reads and conforms the stored output as an
		// image, followed by a marker the tests look for. Decoders stop at the
		// image's end and ignore it.
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pixelPNG)
		fmt.Fprintf(w, "generated %s", r.PathValue("id"))
	})

	api := http.NewServeMux()
	api.HandleFunc("GET /v2/workspaces/{ws}/base-models/defaults", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		writeJSON(w, 200, map[string]any{
			"featured_by_modality":  map[string][]string{"image": {"flux-dev"}},
			"preferred_by_use_case": map[string][]string{},
			"base_models":           []any{},
		})
	})
	api.HandleFunc("POST /v2/workspaces/{ws}/files/upload-url", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)

		f.mu.Lock()
		file := fmt.Sprintf("22222222-2222-2222-2222-%012d", len(f.uploads)+len(f.inferences)*10+len(f.files)*100+1)
		if sum, ok := req["sha256"].(string); ok {
			project, _ := req["project_id"].(string)
			f.files[file] = &hashedFile{sha256: sum, project: project, contentType: fmt.Sprint(req["content_type"])}
		}
		f.mu.Unlock()

		writeJSON(w, 201, map[string]any{
			"file_id": file, "upload_url": f.storageURL() + "/upload/" + file, "content_type": req["content_type"],
			"upload_headers": map[string]string{"x-goog-resumable": "start", "Content-Type": fmt.Sprint(req["content_type"])},
		})
	})
	api.HandleFunc("POST /v2/workspaces/{ws}/files/batch-get", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		var req struct {
			FileIDs []string `json:"file_ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		f.mu.Lock()
		defer f.mu.Unlock()

		found := []map[string]any{}
		for _, id := range req.FileIDs {
			file, ok := f.files[id]
			if !ok {
				continue
			}
			status := "ready"
			switch {
			case file.body == nil:
				status = "uploading"
			case !file.ready:
				status = "failed"
			}
			var project any
			if file.project != "" {
				project = file.project
			}
			found = append(found, map[string]any{
				"file_id": id, "sha256": file.sha256, "project_id": project, "status": status,
				"url": f.storageURL() + "/files/" + id, "size_bytes": len(file.body), "content_type": file.contentType,
				"created_at": "2026-12-16T00:00:00Z",
			})
		}
		writeJSON(w, 200, map[string]any{"files": found})
	})
	// ORC states, with Layer's conditional writes.
	api.HandleFunc("GET /v2/workspaces/{ws}/projects/{project}/orc-states/{key}", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		st, ok := f.states[r.PathValue("project")+"/"+r.PathValue("key")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", fmt.Sprintf(`"%d"`, st.etag))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(st.body)
	})
	api.HandleFunc("PUT /v2/workspaces/{ws}/projects/{project}/orc-states/{key}", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()

		key := r.PathValue("project") + "/" + r.PathValue("key")
		st, exists := f.states[key]
		match, none := r.Header.Get("If-Match"), r.Header.Get("If-None-Match")
		switch {
		case match == "" && none == "":
			w.WriteHeader(http.StatusPreconditionRequired)
			return
		case none == "*" && exists, match != "" && (!exists || match != fmt.Sprintf(`"%d"`, st.etag)):
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}

		status := http.StatusOK
		if !exists {
			st, status = &orcState{}, http.StatusCreated
			f.states[key] = st
		}
		st.body = body
		st.etag++
		w.Header().Set("ETag", fmt.Sprintf(`"%d"`, st.etag))
		writeJSON(w, status, map[string]any{"key": r.PathValue("key"), "etag": fmt.Sprintf(`"%d"`, st.etag), "size_bytes": len(body), "updated_at": "2026-12-16T00:00:00Z"})
	})
	api.HandleFunc("GET /v2/workspaces/{ws}/reference-sets/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.setReads++
		for _, set := range f.sets {
			if set["id"] == r.PathValue("id") {
				writeJSON(w, 200, map[string]any{
					"reference_set_id": set["id"], "name": set["name"], "status": "complete", "has_active_finetune": false,
					"asset_count": 1, "cover_count": 1, "assets": []any{}, "external_refs": []any{},
				})
				return
			}
		}
		writeJSON(w, 404, map[string]any{"status": 404, "error_code": "NOT_FOUND", "detail": "no such set"})
	})
	// Reference sets are found by external ref, whose key names one set, as in Layer.
	api.HandleFunc("GET /v2/workspaces/{ws}/reference-sets", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		namespace, key := r.URL.Query().Get("external_namespace"), r.URL.Query().Get("external_key")

		f.mu.Lock()
		found := []map[string]any{}
		if set := f.setHolding(namespace, key); set != nil {
			found = append(found, map[string]any{
				"reference_set_id": set["id"], "name": set["name"], "has_active_finetune": false,
				"status": "complete", "external_refs": set["external_refs"],
			})
		}
		f.mu.Unlock()

		writeJSON(w, 200, map[string]any{"reference_sets": found, "pagination": map[string]any{"has_more_results": false}})
	})
	api.HandleFunc("POST /v2/workspaces/{ws}/reference-sets", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)

		f.mu.Lock()
		defer f.mu.Unlock()

		refs, _ := req["external_refs"].([]any)
		for _, ref := range refs {
			ref := ref.(map[string]any)
			if set := f.setHolding(ref["namespace"].(string), ref["key"].(string)); set != nil {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"status": 409, "error_code": "EXTERNAL_REF_TAKEN", "detail": "taken", "existing_id": set["id"]})
				return
			}
		}

		req["id"] = fmt.Sprintf("44444444-4444-4444-4444-%012d", len(f.sets)+1)
		f.sets = append(f.sets, req)
		writeJSON(w, 201, map[string]any{"reference_set_id": req["id"], "name": req["name"], "asset_count": 1, "cover_count": 1})
	})
	api.HandleFunc("POST /v2/workspaces/{ws}/inferences/estimate", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		f.mu.Lock()
		f.estimates++
		f.mu.Unlock()
		writeJSON(w, 200, map[string]any{"estimated_price_creative_units": 1.5, "has_sufficient_creative_units": true})
	})
	api.HandleFunc("POST /v2/workspaces/{ws}/inferences", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		req["idempotency_key"] = r.Header.Get("Idempotency-Key")

		f.mu.Lock()
		if f.rateLimited > 0 {
			f.rateLimited--
			f.mu.Unlock()
			writeJSON(w, 429, map[string]any{"status": 429, "error_code": "RATE_LIMITED", "detail": "slow down"})
			return
		}
		f.inferences = append(f.inferences, req)
		id := fmt.Sprintf("33333333-3333-3333-3333-%012d", len(f.inferences))
		f.mu.Unlock()

		writeJSON(w, 202, map[string]any{
			"inference_id": id, "status": "in_progress", "poll_interval_seconds": 1, "created_at": "2026-12-16T00:00:00Z",
			"base_model_id": req["base_model_id"], "reference_set_contributions": []any{}, "reference_sets_degraded": false, "expected_events": []any{},
			"session_id": "55555555-5555-5555-5555-555555555555",
		})
	})
	// Tools: upscale runs on one model, and takes a source and a factor. A run
	// is an inference, kept with the tool it was made with.
	api.HandleFunc("GET /v2/workspaces/{ws}/inference-tools/{tool}/inference-schema", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		if r.PathValue("tool") != "image.upscale" {
			writeJSON(w, 404, map[string]any{"status": 404, "error_code": "INFERENCE_TOOL_NOT_FOUND", "detail": "No model this workspace can run makes " + r.PathValue("tool") + "."})
			return
		}
		if model := r.URL.Query().Get("base_model_id"); model != "" && model != "crisp-upscaler" {
			writeJSON(w, 400, map[string]any{"status": 400, "error_code": "INFERENCE_TOOL_MODEL_NOT_IN_POOL", "detail": "The model cannot run the tool."})
			return
		}
		writeJSON(w, 200, map[string]any{
			"type": "object", "x-base-model-id": "crisp-upscaler",
			"x-source":   map[string]any{"modality": "image", "required": true, "takes_mask": false},
			"properties": map[string]any{"upscale_factor": map[string]any{"type": "string", "enum": []string{"2", "4"}}},
		})
	})
	api.HandleFunc("POST /v2/workspaces/{ws}/inference-tools/{tool}/inferences/estimate", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		f.mu.Lock()
		f.estimates++
		f.mu.Unlock()
		writeJSON(w, 200, map[string]any{"estimated_price_creative_units": 1.5, "has_sufficient_creative_units": true, "base_model_id": "crisp-upscaler"})
	})
	api.HandleFunc("POST /v2/workspaces/{ws}/inference-tools/{tool}/inferences", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		req["idempotency_key"], req["tool"] = r.Header.Get("Idempotency-Key"), r.PathValue("tool")

		f.mu.Lock()
		f.inferences = append(f.inferences, req)
		id := fmt.Sprintf("33333333-3333-3333-3333-%012d", len(f.inferences))
		f.mu.Unlock()

		writeJSON(w, 202, map[string]any{
			"inference_id": id, "status": "in_progress", "poll_interval_seconds": 1, "created_at": "2026-12-16T00:00:00Z",
			"base_model_id": req["base_model_id"], "reference_set_contributions": []any{}, "reference_sets_degraded": false, "expected_events": []any{},
			"session_id": "55555555-5555-5555-5555-555555555555",
		})
	})
	api.HandleFunc("GET /v2/workspaces/{ws}/inferences/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		id := r.PathValue("id")

		f.mu.Lock()
		var n int
		_, _ = fmt.Sscanf(id, "33333333-3333-3333-3333-%012d", &n)
		if !f.priorRuns[id] && (n < 1 || n > len(f.inferences)) {
			f.mu.Unlock()
			writeJSON(w, 404, map[string]any{"status": 404, "title": "Not Found", "error_code": "INFERENCE_NOT_FOUND"})
			return
		}
		f.polls[id]++
		polls := f.polls[id]
		f.mu.Unlock()

		run := map[string]any{"inference_id": id, "status": "in_progress", "poll_interval_seconds": 1, "reference_set_contributions": []any{}, "reference_sets_degraded": false}
		if polls >= 2 {
			run["status"] = "complete"
			run["outputs"] = []map[string]any{{"file_id": id, "url": f.storageURL() + "/media/" + id, "content_type": "image/png"}}
		}
		writeJSON(w, 200, run)
	})

	// Slots, and the sessions people fill them in.
	api.HandleFunc("POST /v2/workspaces/{ws}/sessions", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)

		f.mu.Lock()
		f.sessions = append(f.sessions, req)
		id := fmt.Sprintf("99999999-9999-9999-9999-%012d", len(f.sessions))
		f.mu.Unlock()

		writeJSON(w, 201, map[string]any{"session_id": id, "name": req["name"], "project_id": req["project_id"], "created_at": "2026-12-22T00:00:00Z"})
	})
	api.HandleFunc("POST /v2/workspaces/{ws}/projects/{project}/slots", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		var req struct {
			Label   string   `json:"label"`
			Ref     string   `json:"ref"`
			Session string   `json:"session_id"`
			Files   []string `json:"file_ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		f.mu.Lock()
		defer f.mu.Unlock()
		for _, s := range f.slots {
			if s.project == r.PathValue("project") && s.ref == req.Ref && s.status == "open" {
				writeJSON(w, 200, s.json())
				return
			}
		}
		s := &fakeSlot{
			id: fmt.Sprintf("77777777-7777-7777-7777-%012d", len(f.slots)+1), project: r.PathValue("project"),
			ref: req.Ref, label: req.Label, session: req.Session, status: "open", candidates: req.Files,
		}
		f.slots = append(f.slots, s)
		writeJSON(w, 201, s.json())
	})
	api.HandleFunc("GET /v2/workspaces/{ws}/projects/{project}/slots", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		found := []map[string]any{}
		for i := len(f.slots) - 1; i >= 0; i-- {
			if s := f.slots[i]; s.project == r.PathValue("project") && s.ref == r.URL.Query().Get("ref") {
				found = append(found, s.json())
			}
		}
		writeJSON(w, 200, map[string]any{"slots": found, "has_more_results": false, "next_cursor": nil})
	})
	api.HandleFunc("GET /v2/workspaces/{ws}/projects/{project}/slots/{slot}", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		if s := f.slot(r.PathValue("slot")); s != nil {
			writeJSON(w, 200, s.json())
			return
		}
		writeJSON(w, 404, map[string]any{"status": 404, "error_code": "SLOT_NOT_FOUND"})
	})
	api.HandleFunc("POST /v2/workspaces/{ws}/projects/{project}/slots/{slot}/cancel", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		s := f.slot(r.PathValue("slot"))
		switch {
		case s == nil:
			writeJSON(w, 404, map[string]any{"status": 404, "error_code": "SLOT_NOT_FOUND"})
		case s.status == "filled":
			writeJSON(w, 409, map[string]any{"status": 409, "error_code": "SLOT_NOT_OPEN"})
		default:
			s.status = "canceled"
			writeJSON(w, 200, s.json())
		}
	})
	// A file: one uploaded with its hash, or one a run made.
	api.HandleFunc("GET /v2/workspaces/{ws}/files/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		id := r.PathValue("id")
		f.mu.Lock()
		file, ok := f.files[id]
		f.mu.Unlock()
		url, contentType := f.storageURL()+"/media/"+id, "image/png"
		if ok {
			url, contentType = f.storageURL()+"/files/"+id, file.contentType
		}
		writeJSON(w, 200, map[string]any{
			"file_id": id, "url": url, "content_type": contentType, "size_bytes": 1, "status": "ready", "created_at": "2026-12-22T00:00:00Z",
		})
	})

	api.HandleFunc("GET /v2/workspaces/{ws}/trends", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.trendQueries = append(f.trendQueries, r.URL.RawQuery)

		// Pages of two, whatever the limit, so the plugin has to follow
		// the cursor.
		start, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		end := min(start+2, len(f.trends))
		page := map[string]any{"has_more_results": end < len(f.trends)}
		if end < len(f.trends) {
			page["next_cursor"] = strconv.Itoa(end)
		}
		writeJSON(w, 200, map[string]any{"trends": f.trends[start:end], "pagination": page})
	})
	api.HandleFunc("GET /v1/workspaces/{ws}/scoring-rules", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		writeJSON(w, 200, map[string]any{"rules": []map[string]any{
			{"rule_id": brandRule, "name": "brand", "prompt": "on brand", "threshold": 70, "is_nominated": true, "is_project_rule": false, "reference_image_count": 2, "run_mode": "on_demand"},
			{"rule_id": hornsRule, "name": "Yeti has two horns", "prompt": "two horns", "threshold": nil, "is_nominated": false, "is_project_rule": false, "reference_image_count": 0, "run_mode": "on_demand"},
		}})
	})
	api.HandleFunc("POST /v1/workspaces/{ws}/scores", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		req["idempotency_key"] = r.Header.Get("Idempotency-Key")

		f.mu.Lock()
		f.scoreRequests = append(f.scoreRequests, req)
		run := fmt.Sprintf("44444444-4444-4444-4444-%012d", len(f.scoreRequests))
		f.runFiles[run], _ = req["file_ids"].([]any)
		f.runRules[run], _ = req["rule_ids"].([]any)
		f.mu.Unlock()

		writeJSON(w, 202, map[string]any{"file_count": len(f.runFiles[run]), "requested_pair_count": len(f.runFiles[run]), "rule_ids": req["rule_ids"], "scoring_run_id": run})
	})
	api.HandleFunc("GET /v1/workspaces/{ws}/scoring-runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		id := r.PathValue("id")

		f.mu.Lock()
		f.polls[id]++
		polls := f.polls[id]
		files, rules := f.runFiles[id], f.runRules[id]
		f.mu.Unlock()

		run := map[string]any{"scoring_run_id": id, "status": "pending", "poll_interval_seconds": 1, "requested_pair_count": len(files), "completed_pair_count": 0, "file_ids": files, "rule_ids": rules}
		if polls >= 2 {
			var scores []map[string]any
			for _, file := range files {
				for _, rule := range rules {
					scores = append(scores, map[string]any{"file_id": file, "rule_id": rule, "rule_name": "rule", "score": ruleScores[rule.(string)], "rationale": "judged by the fake"})
				}
			}
			run["status"], run["completed_pair_count"], run["scores"] = "complete", len(scores), scores
		}
		writeJSON(w, 200, run)
	})

	// Channel exports: pending until polled twice, then published. A retry
	// with the same idempotency key gets the first export back.
	exportOutput := func(i int, status string) map[string]any {
		req := f.exports[i]
		out := map[string]any{
			"channel_export_id": exportID(i), "channel": req["channel"], "kind": "POST", "placement_key": req["placement_key"],
			"account": req["account"], "file_ids": req["file_ids"], "copy_texts": map[string]any{}, "name": fmt.Sprintf("%v [E-%08d]", req["name"], i+1),
			"code": fmt.Sprintf("E-%08d", i+1), "replaces_id": req["replaces_id"], "status": status, "created_at": "2026-12-17T00:00:00Z",
		}
		if status == "published" {
			out["external_id"], out["url"] = fmt.Sprintf("12021000000%04d", i+1), fmt.Sprintf("https://adsmanager.facebook.com/adsmanager/manage/ads?selected_ad_ids=12021000000%04d", i+1)
		}
		return out
	}
	api.HandleFunc("POST /v2/workspaces/{ws}/channel-exports", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		req["idempotency_key"] = r.Header.Get("Idempotency-Key")

		f.mu.Lock()
		defer f.mu.Unlock()
		for i, old := range f.exports {
			if old["idempotency_key"] == req["idempotency_key"] {
				writeJSON(w, 202, exportOutput(i, "pending"))
				return
			}
		}
		f.exports = append(f.exports, req)
		writeJSON(w, 202, exportOutput(len(f.exports)-1, "pending"))
	})
	api.HandleFunc("GET /v2/workspaces/{ws}/channel-exports/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		i := exportIndex(r.PathValue("id"))
		if i < 0 || i >= len(f.exports) {
			writeJSON(w, 404, map[string]any{"status": 404, "error_code": "CHANNEL_EXPORT_NOT_FOUND", "detail": "no such export"})
			return
		}
		f.polls[r.PathValue("id")]++
		status := "pending"
		if f.polls[r.PathValue("id")] >= 2 {
			status = "published"
		}
		writeJSON(w, 200, exportOutput(i, status))
	})
	// Daily results: every published export delivered on each of the last
	// three days, and so did an ad Layer made for someone else.
	api.HandleFunc("GET /v2/workspaces/{ws}/channel-exports/results", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		since, _ := time.Parse(time.DateOnly, r.URL.Query().Get("since"))
		until, _ := time.Parse(time.DateOnly, r.URL.Query().Get("until"))

		f.mu.Lock()
		defer f.mu.Unlock()
		f.resultSpans = append(f.resultSpans, [2]string{r.URL.Query().Get("since"), r.URL.Query().Get("until")})

		names := map[string]string{"77777777-7777-7777-7777-777777777777": "Someone else's ad [E-77777777]"}
		for i := range f.exports {
			if f.polls[exportID(i)] >= 2 {
				names[exportID(i)] = exportOutput(i, "published")["name"].(string)
			}
		}
		results := []map[string]any{}
		today := time.Now().UTC().Truncate(24 * time.Hour)
		for days := 3; days >= 1; days-- {
			day := today.AddDate(0, 0, -days)
			if day.Before(since) || day.After(until) {
				continue
			}
			for id, name := range names {
				results = append(results, map[string]any{
					"channel_export_id": id, "code": name[len(name)-11 : len(name)-1], "name": name, "external_id": "1202" + id[len(id)-4:],
					"day": day.Format(time.DateOnly), "currency": "USD", "values": map[string]any{"spend": 1.5, "impressions": 100, "clicks": 3},
				})
			}
		}
		metrics := []map[string]any{
			{"name": "spend", "unit": "currency", "additive": true, "description": "Amount spent."},
			{"name": "impressions", "unit": "count", "additive": true, "description": "Times it was on a screen."},
			{"name": "clicks", "unit": "count", "additive": true, "description": "Clicks to its destination."},
		}
		writeJSON(w, 200, map[string]any{"since": r.URL.Query().Get("since"), "until": r.URL.Query().Get("until"), "metrics": metrics, "results": results})
	})
	api.HandleFunc("POST /v2/workspaces/{ws}/channel-exports/{id}/retire", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		i := exportIndex(r.PathValue("id"))
		if i < 0 || i >= len(f.exports) {
			writeJSON(w, 404, map[string]any{"status": 404, "error_code": "CHANNEL_EXPORT_NOT_FOUND", "detail": "no such export"})
			return
		}
		f.retired = append(f.retired, r.PathValue("id"))
		writeJSON(w, 202, exportOutput(i, "retiring"))
	})

	f.api = httptest.NewServer(api)
	f.storage = httptest.NewServer(storage)
	t.Cleanup(f.api.Close)
	t.Cleanup(f.storage.Close)

	return f
}

// exportID is the ID of the fake's i-th channel export, and exportIndex the
// reverse, -1 for an ID that is not one.
func exportID(i int) string {
	return fmt.Sprintf("66666666-6666-6666-6666-%012d", i+1)
}

func exportIndex(id string) int {
	var n int
	if _, err := fmt.Sscanf(id, "66666666-6666-6666-6666-%012d", &n); err != nil {
		return -1
	}
	return n - 1
}

// setHolding returns the set holding an external ref; f.mu must be held.
func (f *fakeLayer) setHolding(namespace, key string) map[string]any {
	for _, set := range f.sets {
		refs, _ := set["external_refs"].([]any)
		for _, ref := range refs {
			ref := ref.(map[string]any)
			if ref["namespace"] == namespace && ref["key"] == key {
				return set
			}
		}
	}

	return nil
}

// pixelPNG is a one-pixel PNG.
var pixelPNG = func() []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1)))
	return buf.Bytes()
}()

func (f *fakeLayer) storageURL() string {
	return strings.Replace(f.storage.URL, "127.0.0.1", "localhost", 1)
}

func (f *fakeLayer) recordAuth(r *http.Request) {
	f.mu.Lock()
	f.apiAuth = append(f.apiAuth, r.Header.Get("Authorization"))
	f.mu.Unlock()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ---- Project ----

func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..")
}

func buildPlugin(t *testing.T, dir string) {
	t.Helper()

	cmd := exec.Command("go", "build", "-tags", "orctest", "-buildmode=c-shared", "-o", filepath.Join(dir, "layer.wasm"), ".")
	cmd.Dir = repoRoot()
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, out)
	}
}

func write(t *testing.T, root, rel, content string) {
	t.Helper()

	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func orc(t *testing.T, args ...string) string {
	t.Helper()

	cmd := exec.Command("go", append([]string{"tool", "orc"}, args...)...)
	cmd.Dir = repoRoot()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("orc %s: %v\n%s", strings.Join(args, " "), err, out.String())
	}

	return out.String()
}

// project writes the test project, with extra plugin config such as a
// spending limit, and returns its root.
func project(t *testing.T, f *fakeLayer, extraConfig string) string {
	t.Helper()

	t.Setenv("ORC_CACHE_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("ORC_CREDENTIAL_LAYER", apiKey)

	root := t.TempDir()
	buildPlugin(t, root)

	write(t, root, "project.yaml", fmt.Sprintf(`version: orc/v1
kind: Project
name: layer-e2e
plugins:
  layer: { path: layer.wasm, config: { workspace: %q, base_url: %q%s } }
routes:
  generate:
    "image.*": layer
locales: [en]
`, workspace, f.api.URL, extraConfig))
	write(t, root, "refs/yeti_front.png", "front view of the yeti")
	write(t, root, "entities.yaml", `version: orc/v1
kind: Entity
name: yeti
type: character
refs: { front: refs/yeti_front.png }
prompt: a white yeti with two curled horns
`)
	write(t, root, "assets.yaml", `version: orc/v1
kind: Asset
name: key_art
recipe: image.key_art
prompt: the yeti at the festival gate
uses: [entity.yeti]
---
version: orc/v1
kind: Asset
name: variant
recipe: image.variation
prompt: the same scene at dawn
from: asset.key_art
uses: [entity.yeti]
`)

	return root
}

func TestBuildWithLayer(t *testing.T) {
	f := newFake(t)
	root := project(t, f, "")

	orc(t, "init", "--yes", root)
	out := orc(t, "build", "--yes", root)
	if !strings.Contains(out, "Build complete: 2 built") {
		t.Fatalf("build output:\n%s", out)
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	// Layer's API got the key orc added; storage got no Authorization header.
	for _, auth := range f.apiAuth {
		if auth != "Bearer "+apiKey {
			t.Errorf("API request with Authorization %q", auth)
		}
	}

	if len(f.uploads) != 2 {
		t.Fatalf("uploads = %+v\ninferences = %+v\nbuild:\n%s", f.uploads, f.inferences, out)
	}
	if u := f.uploads[0]; u.body != "front view of the yeti" || u.contentLength != int64(len(u.body)) || u.auth != "" {
		t.Errorf("entity upload = %+v", u)
	}

	// The yeti became one reference set, made from its upload: named after the
	// entity and described by its prompt. Layer stores nothing of orc's on it:
	// orc keeps the set's ID.
	if len(f.sets) != 1 {
		t.Fatalf("reference sets = %+v", f.sets)
	}
	set := f.sets[0]
	if set["name"] != "yeti" || set["description"] != "a white yeti with two curled horns" || set["category"] != "character" ||
		len(set["file_ids"].([]any)) != 1 || set["external_refs"] != nil {
		t.Errorf("reference set = %v", set)
	}
	if u := f.uploads[1]; !strings.Contains(u.body, "generated 33333333") || u.auth != "" {
		t.Errorf("key art upload = %+v", u)
	}

	// The key art is guided by the yeti's view, and the variant starts from the key art.
	if len(f.inferences) != 2 {
		t.Fatalf("inferences = %+v", f.inferences)
	}
	keyArt, variant := f.inferences[0], f.inferences[1]
	if keyArt["prompt"] != "the yeti at the festival gate. a white yeti with two curled horns" || keyArt["base_model_id"] != "flux-dev" || keyArt["session_name"] != "orc" {
		t.Errorf("key art request = %v", keyArt)
	}
	for name, run := range map[string]map[string]any{"key art": keyArt, "variant": variant} {
		refSets, _ := run["reference_sets"].([]any)
		if len(refSets) != 1 || refSets[0].(map[string]any)["set_id"] != set["id"] {
			t.Errorf("%s reference sets = %v", name, run["reference_sets"])
		}
	}
	if _, ok := keyArt["guidance_files"]; ok {
		t.Errorf("key art guidance = %v; the yeti's images go through its set", keyArt["guidance_files"])
	}
	if g := variant["guidance_files"].([]any); g[0].(map[string]any)["type"] != "init_image" {
		t.Errorf("variant guidance = %v", g)
	}
	if key, _ := keyArt["idempotency_key"].(string); !strings.HasPrefix(key, "orc-") {
		t.Errorf("idempotency key = %q", key)
	}
	if f.estimates != 2 {
		t.Errorf("estimates = %d, want one before each run", f.estimates)
	}

	if out := orc(t, "plan", root); !strings.Contains(out, "No changes. 2 outputs up to date.") {
		t.Errorf("plan after build:\n%s", out)
	}
	uploads := len(f.uploads)
	setID := set["id"]
	f.mu.Unlock()

	// orc keeps the set's ID in its state, under the entity and the plugin.
	var st struct {
		Resources map[string]map[string]struct {
			Key string `json:"key"`
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"resources"`
	}
	if err := json.Unmarshal([]byte(readFile(t, root, ".orc/state.json")), &st); err != nil {
		t.Fatal(err)
	}
	if got := st.Resources["entity.yeti"]["layer"]; got.ID != setID || got.Key == "" {
		t.Errorf("the state's resource for the yeti = %+v, want set %v with a key", got, setID)
	}
	// Each asset keeps the run that made it, to open in Layer. The fake is not
	// a Layer stack over https, so there is no link to the app.
	for node, run := range map[string]string{"asset.key_art": "33333333-3333-3333-3333-000000000001", "asset.variant": "33333333-3333-3333-3333-000000000002"} {
		if got := st.Resources[node]["layer"]; got.ID != run || got.Key != "" || got.URL != "" {
			t.Errorf("the state's resource for %s = %+v, want run %s", node, got, run)
		}
	}

	// A new prompt rebuilds both in a new process. orc passes back the set's
	// ID and the files' IDs: the set is checked, not looked for, and nothing
	// is made or uploaded again except the new key art for the variant.
	write(t, root, "assets.yaml", strings.Replace(readFile(t, root, "assets.yaml"), "the yeti at the festival gate", "the yeti at the winter gate", 1))
	orc(t, "build", "--yes", root)

	f.mu.Lock()
	if len(f.sets) != 1 || len(f.inferences) != 4 || f.setReads == 0 {
		t.Errorf("after the second build: %d sets, %d runs, %d set reads; want 1, 4 and some", len(f.sets), len(f.inferences), f.setReads)
	}
	if got := len(f.uploads) - uploads; got != 1 {
		t.Errorf("the second build uploaded %d files, want only the new key art", got)
	}
}

func TestTheRoutesModelReachesLayer(t *testing.T) {
	f := newFake(t)
	root := project(t, f, `, models: { image: from-config }`)
	write(t, root, "project.yaml", strings.Replace(readFile(t, root, "project.yaml"),
		`"image.*": layer`, `"image.*": layer
    "image.key_art": { plugin: layer, model: from-route }`, 1))

	orc(t, "init", "--yes", root)
	orc(t, "build", "--yes", root)

	f.mu.Lock()
	defer f.mu.Unlock()

	if len(f.inferences) != 2 {
		t.Fatalf("inferences = %+v", f.inferences)
	}
	if got := f.inferences[0]["base_model_id"]; got != "from-route" {
		t.Errorf("key art ran on %v, want the model its route names", got)
	}
	if got := f.inferences[1]["base_model_id"]; got != "from-config" {
		t.Errorf("the variant ran on %v, want the config's model: its route names none", got)
	}
}

func readFile(t *testing.T, root, rel string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestRunAboveTheSpendingLimitIsRefused(t *testing.T) {
	f := newFake(t)
	root := project(t, f, ", max_creative_units: 1")

	orc(t, "init", "--yes", root)

	cmd := exec.Command("go", "tool", "orc", "build", "--yes", root)
	cmd.Dir = repoRoot()
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the build succeeded above the limit:\n%s", out)
	}
	if !strings.Contains(string(out), "flux-dev is estimated at 1.50 CU for this run, above config.max_creative_units (1)") {
		t.Errorf("build output:\n%s", out)
	}

	f.mu.Lock()
	if len(f.inferences) != 0 {
		t.Errorf("%d runs were submitted above the limit", len(f.inferences))
	}
	f.mu.Unlock()

	// The set made before the refusal is used once the limit is raised: the
	// yeti is not uploaded or made again.
	write(t, root, "project.yaml", strings.Replace(readFile(t, root, "project.yaml"), "max_creative_units: 1", "max_creative_units: 2", 1))
	orc(t, "build", "--yes", root)
	checkOneYeti(t, f)
}

// A run Layer refuses for now is retried with the set already made for it.
func TestARetriedRunUsesTheSameReferenceSet(t *testing.T) {
	f := newFake(t)
	f.rateLimited = 1
	root := project(t, f, "")

	orc(t, "init", "--yes", root)
	orc(t, "build", "--yes", root)

	if f.rateLimited != 0 {
		t.Fatal("no run was rate limited")
	}
	checkOneYeti(t, f)
}

// checkOneYeti fails unless both assets ran with one set for the yeti, whose
// image was uploaded once.
func checkOneYeti(t *testing.T, f *fakeLayer) {
	t.Helper()

	f.mu.Lock()
	defer f.mu.Unlock()

	uploads := 0
	for _, u := range f.uploads {
		if u.body == "front view of the yeti" {
			uploads++
		}
	}
	if len(f.sets) != 1 || uploads != 1 || len(f.inferences) != 2 {
		t.Errorf("%d sets, %d uploads of the yeti and %d runs; want 1, 1 and 2", len(f.sets), uploads, len(f.inferences))
	}
}

// A recipe that names a Layer tool runs the tool on the asset it is from.
func TestBuildWithATool(t *testing.T) {
	f := newFake(t)
	root := project(t, f, "")
	write(t, root, "assets.yaml", `version: orc/v1
kind: Asset
name: key_art
recipe: image.key_art
prompt: the festival gate
---
version: orc/v1
kind: Asset
name: key_art_4k
recipe: image.upscale
from: asset.key_art
upscale_factor: "4"
`)

	orc(t, "init", "--yes", root)
	if out := orc(t, "build", "--yes", root); !strings.Contains(out, "Build complete: 2 built") {
		t.Fatalf("build output:\n%s", out)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.inferences) != 2 || f.estimates != 2 {
		t.Fatalf("%d estimates, inferences = %+v", f.estimates, f.inferences)
	}
	run := f.inferences[1]
	if run["tool"] != "image.upscale" || run["base_model_id"] != "crisp-upscaler" || run["session_name"] != "orc" || run["source_file_id"] == nil {
		t.Errorf("run = %v", run)
	}
	if in := run["input"].(map[string]any); len(in) != 1 || in["upscale_factor"] != "4" {
		t.Errorf("input = %v", in)
	}
	if key, _ := run["idempotency_key"].(string); !strings.HasPrefix(key, "orc-") {
		t.Errorf("idempotency key = %q", key)
	}
	if len(f.uploads) != 1 {
		t.Errorf("uploads = %+v, want only the key art", f.uploads)
	}

	// A tool's run is kept under its asset, like a plain generation's.
	var st struct {
		Resources map[string]map[string]struct {
			ID string `json:"id"`
		} `json:"resources"`
	}
	if err := json.Unmarshal([]byte(readFile(t, root, ".orc/state.json")), &st); err != nil {
		t.Fatal(err)
	}
	if got := st.Resources["asset.key_art_4k"]["layer"].ID; got != "33333333-3333-3333-3333-000000000002" {
		t.Errorf("the state's run for the upscale = %q, want the tool's run", got)
	}
}

// A tool the workspace cannot run is an error, never a plain generation.
func TestAToolTheWorkspaceCannotRunIsRefused(t *testing.T) {
	f := newFake(t)
	root := project(t, f, "")
	write(t, root, "assets.yaml", "version: orc/v1\nkind: Asset\nname: sky\nrecipe: image.skybox\nprompt: a winter sky\n")

	orc(t, "init", "--yes", root)
	cmd := exec.Command("go", "tool", "orc", "build", "--yes", root)
	cmd.Dir = repoRoot()
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "INFERENCE_TOOL_NOT_FOUND") {
		t.Errorf("err = %v, output:\n%s", err, out)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.inferences) != 0 {
		t.Errorf("inferences = %+v", f.inferences)
	}
}

func TestJudgeWithScoringRules(t *testing.T) {
	f := newFake(t)

	// The brand test uses the rule named brand; yeti_horns is mapped to a
	// rule with no threshold, so config.min_score decides it.
	root := project(t, f, `, rules: { test.yeti_horns: "Yeti has two horns" }, min_score: 50`)
	write(t, root, "project.yaml", strings.Replace(readFile(t, root, "project.yaml"), `    "image.*": layer
`, `    "image.*": layer
  judge: layer
`, 1))
	write(t, root, "studio.yaml", `version: orc/v1
kind: Entity
name: studio
type: brand
palette: ["#1B3A5C"]
`)
	write(t, root, "tile.yaml", `version: orc/v1
kind: Deliverable
name: tile
from: asset.key_art
target: store.tile
---
version: orc-targets/v1
id: store.tile
network: store
placement: Tile
media: [image]
`)
	write(t, root, "tests.yaml", `version: orc/v1
kind: Test
name: brand
type: brand
entity: entity.studio
---
version: orc/v1
kind: Test
name: yeti_horns
assert: the yeti has exactly two horns
`)

	orc(t, "init", "--yes", root)
	orc(t, "build", "--yes", root)

	out := orc(t, "test", "--yes", root)
	if !strings.Contains(out, "Tests: 2 passed, 0 failed, 0 not built. Judged 2, reused 0") {
		t.Fatalf("test output:\n%s", out)
	}

	f.mu.Lock()
	requests := append([]map[string]any(nil), f.scoreRequests...)
	f.mu.Unlock()

	// One scoring run per case, each against its test's rule, for the tile's
	// uploaded file.
	if len(requests) != 2 {
		t.Fatalf("score requests = %+v", requests)
	}
	rules := map[string]bool{}
	for _, req := range requests {
		ids, _ := req["rule_ids"].([]any)
		files, _ := req["file_ids"].([]any)
		if len(ids) != 1 || len(files) != 1 {
			t.Errorf("score request = %v", req)
			continue
		}
		rules[ids[0].(string)] = true
		if key, _ := req["idempotency_key"].(string); !strings.HasPrefix(key, "orc-judge-") {
			t.Errorf("idempotency key = %q", key)
		}
	}
	if !rules[brandRule] || !rules[hornsRule] {
		t.Errorf("rules scored against = %v", rules)
	}

	// Verdicts are reused until something changes.
	if out := orc(t, "test", "--yes", root); !strings.Contains(out, "Judged 0, reused 2") {
		t.Errorf("second run:\n%s", out)
	}
}

const layerProject = "66666666-6666-6666-6666-666666666666"

// TestOutputsAndStateLiveInLayer stores outputs with the plugin as storage,
// in a Layer project, and the state with orc's http store in the same
// project's ORC states: a machine with an empty .orc builds on what is there.
func TestOutputsAndStateLiveInLayer(t *testing.T) {
	f := newFake(t)
	root := project(t, f, fmt.Sprintf(", project: %q", layerProject))
	t.Setenv("ORC_STATE_HTTP_TOKEN", apiKey)

	stateURL := fmt.Sprintf("%s/v2/workspaces/%s/projects/%s/orc-states/main", f.api.URL, workspace, layerProject)
	write(t, root, "project.yaml", strings.Replace(readFile(t, root, "project.yaml"), "plugins:\n",
		fmt.Sprintf("storage: layer\nstate: { type: http, address: %q }\nplugins:\n", stateURL), 1))
	write(t, root, "deliverables.yaml", `version: orc/v1
kind: Deliverable
name: poster
from: asset.key_art
target: meta.feed
`)
	write(t, root, "targets.yaml", `version: orc-targets/v1
id: meta.feed
network: meta
placement: Feed
media: [image]
`)

	orc(t, "init", "--yes", root)
	if out := orc(t, "build", "--yes", root); !strings.Contains(out, "Build complete: 3 built") {
		t.Fatalf("build output:\n%s", out)
	}

	// The state is in Layer, not on this machine.
	if _, err := os.Stat(filepath.Join(root, ".orc", "state.json")); err == nil {
		t.Error("the state was written locally")
	}
	f.mu.Lock()
	st, ok := f.states[layerProject+"/main"]
	f.mu.Unlock()
	if !ok {
		t.Fatal("Layer holds no ORC state for the project")
	}
	var doc struct {
		Nodes map[string]struct {
			Outputs []string `json:"outputs"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(st.body, &doc); err != nil {
		t.Fatal(err)
	}

	// Every output is a file in the Layer project, verified by its hash.
	f.mu.Lock()
	outputs := 0
	for id, node := range doc.Nodes {
		for _, ref := range node.Outputs {
			outputs++
			if file := f.fileWithHash(strings.TrimPrefix(ref, "sha256:")); file == nil || file.project != layerProject {
				t.Errorf("%s output %s is not a file in the Layer project", id, ref)
			}
		}
	}
	// The variant starts from the key art's stored file instead of a second
	// upload of it.
	keyArtUploads := 0
	for _, u := range f.uploads {
		if strings.Contains(u.body, "generated 33333333-3333-3333-3333-000000000001") {
			keyArtUploads++
		}
	}
	// Its guidance names that file.
	keyArtFile := ""
	for id, file := range f.files {
		if file.ready && strings.Contains(string(file.body), "generated 33333333-3333-3333-3333-000000000001") {
			keyArtFile = id
		}
	}
	variant := f.inferences[1]
	if g, _ := variant["guidance_files"].([]any); keyArtFile == "" || len(g) == 0 || g[0].(map[string]any)["file_id"] != keyArtFile {
		t.Errorf("variant guidance = %v, want the stored key art %s", variant["guidance_files"], keyArtFile)
	}
	f.mu.Unlock()
	if outputs != 3 {
		t.Errorf("the state records %d outputs, want 3", outputs)
	}
	if keyArtUploads != 1 {
		t.Errorf("the key art was uploaded %d times, want once", keyArtUploads)
	}

	// Another machine: no .orc at all. The plan comes from Layer's state,
	// and lint reads the poster from Layer's media host.
	if err := os.RemoveAll(filepath.Join(root, ".orc")); err != nil {
		t.Fatal(err)
	}
	if out := orc(t, "plan", root); !strings.Contains(out, "No changes. 3 outputs up to date.") {
		t.Errorf("plan on a fresh machine:\n%s", out)
	}
	cmd := exec.Command("go", "tool", "orc", "lint", root)
	cmd.Dir = repoRoot()
	out, _ := cmd.CombinedOutput()
	if !strings.Contains(string(out), "Checked 1 files") {
		t.Errorf("lint on a fresh machine did not read the poster:\n%s", out)
	}
	f.mu.Lock()
	if f.mediaGets == 0 {
		t.Error("nothing was downloaded from Layer's media host")
	}
	f.mu.Unlock()
}

// fileWithHash returns the ready file with a hash; f.mu must be held.
func (f *fakeLayer) fileWithHash(sum string) *hashedFile {
	for _, file := range f.files {
		if file.ready && file.sha256 == sum {
			return file
		}
	}

	return nil
}

func trend(id, title string, rank int) map[string]any {
	return map[string]any{
		"trend_id": id, "type": "top", "source": "tiktok", "title": title, "summary": title + " are everywhere.",
		"rank": rank, "match_count": 0, "created_at": "2026-12-01T00:00:00Z",
	}
}

func TestTrendsFeed(t *testing.T) {
	f := newFake(t)
	const forts = "8a1f0000-0000-0000-0000-000000000001"
	f.trends = []map[string]any{
		trend(forts, "Snow forts", 1),
		trend("8a1f0000-0000-0000-0000-000000000002", "Ice slides", 2),
		trend("8a1f0000-0000-0000-0000-000000000003", "Yeti dances", 3),
		trend("8a1f0000-0000-0000-0000-000000000004", "Frozen lakes", 4),
	}

	root := project(t, f, "")
	write(t, root, "project.yaml", strings.Replace(readFile(t, root, "project.yaml"), "routes:\n", "routes:\n  feeds:\n    \"layer://\": layer\n", 1))
	write(t, root, "trends.yaml", `version: orc/v1
kind: Feed
name: trends
source: layer://trends/top/tiktok?limit=3
use: inspiration
on_change: propose
---
version: orc/v1
kind: Asset
name: banner
recipe: image.banner
prompt: A festival banner
from: [feed.trends#`+forts+`]
`)

	orc(t, "init", "--yes", root)
	out := orc(t, "build", "--yes", root)
	if !strings.Contains(out, "Build complete: 3 built") {
		t.Fatalf("build output:\n%s", out)
	}

	lock := readFile(t, root, "orc.lock")
	if !strings.Contains(lock, `"source": "layer://trends/top/tiktok?limit=3"`) || !strings.Contains(lock, "Yeti dances") || strings.Contains(lock, "Frozen lakes") || strings.Contains(lock, `"rank"`) {
		t.Errorf("orc.lock does not pin the first 3 trends without their ranks:\n%s", lock)
	}

	f.mu.Lock()
	queries := append([]string(nil), f.trendQueries...)
	var banner map[string]any
	for _, inf := range f.inferences {
		if strings.HasPrefix(fmt.Sprint(inf["prompt"]), "A festival banner") {
			banner = inf
		}
	}
	f.mu.Unlock()

	if len(queries) != 2 || !strings.Contains(queries[0], "source=tiktok") || !strings.Contains(queries[0], "type=top") || !strings.Contains(queries[1], "cursor=2") {
		t.Errorf("trend queries = %q", queries)
	}
	if banner == nil || banner["prompt"] != "A festival banner. Snow forts: Snow forts are everywhere" {
		t.Errorf("the banner's inference: %v", banner)
	}

	// The board reorders: the snapshot does not change, so nothing waits.
	f.mu.Lock()
	f.trends[0], f.trends[1] = f.trends[1], f.trends[0]
	f.trends[0]["rank"], f.trends[1]["rank"] = 1, 2
	f.mu.Unlock()
	if out := orc(t, "plan", root); strings.Contains(out, "feed.trends") || !strings.Contains(out, "No changes") {
		t.Errorf("plan after a reorder:\n%s", out)
	}

	// A new trend charts: the propose policy says so, and keeps the snapshot.
	f.mu.Lock()
	f.trends[2] = trend("8a1f0000-0000-0000-0000-000000000005", "Aurora skies", 3)
	f.mu.Unlock()
	if out := orc(t, "plan", root); !strings.Contains(out, "? feed.trends  a newer snapshot is waiting: run orc feed update trends") {
		t.Errorf("plan after a new trend:\n%s", out)
	}
}

// TestImportFromLayer adopts work made in Layer before the project used orc:
// the key art from an inference that is still running, which orc then polls,
// and the variant from a file. Nothing is generated, estimated or uploaded,
// and the file's ID goes to the state under its hash.
func TestImportFromLayer(t *testing.T) {
	f := newFake(t)
	root := project(t, f, "")

	const keyArtRun = "33333333-3333-3333-3333-999999999999"
	const variantFile = "22222222-2222-2222-2222-999999999999"
	f.priorRuns = map[string]bool{keyArtRun: true}
	sum := sha256.Sum256(pixelPNG)
	f.files[variantFile] = &hashedFile{sha256: hex.EncodeToString(sum[:]), contentType: "image/png", body: pixelPNG, ready: true}

	write(t, root, "imports.yaml", fmt.Sprintf(`version: orc/v1
kind: Import
name: key_art
to: asset.key_art
id: %s
---
version: orc/v1
kind: Import
name: variant
to: asset.variant
id: %s
`, keyArtRun, variantFile))

	orc(t, "init", "--yes", root)
	if out := orc(t, "plan", root); !strings.Contains(out, "2 to import") {
		t.Fatalf("plan:\n%s", out)
	}
	out := orc(t, "build", "--yes", root)
	for _, want := range []string{"imported asset.key_art (id " + keyArtRun + ")", "imported asset.variant (id " + variantFile + ")"} {
		if !strings.Contains(out, want) {
			t.Errorf("build output lacks %q:\n%s", want, out)
		}
	}

	f.mu.Lock()
	if len(f.inferences) != 0 || f.estimates != 0 || len(f.uploads) != 0 {
		t.Errorf("the import ran %d inferences, %d estimates and %d uploads; want none", len(f.inferences), f.estimates, len(f.uploads))
	}
	if f.polls[keyArtRun] < 2 {
		t.Errorf("the running inference was read %d times; orc should poll it to completion", f.polls[keyArtRun])
	}
	f.mu.Unlock()

	var st struct {
		Nodes map[string]struct {
			Outputs  []string `json:"outputs"`
			Imported string   `json:"imported"`
		} `json:"nodes"`
		Resources map[string]map[string]struct {
			ID string `json:"id"`
		} `json:"resources"`
	}
	if err := json.Unmarshal([]byte(readFile(t, root, ".orc/state.json")), &st); err != nil {
		t.Fatal(err)
	}
	if n := st.Nodes["asset.key_art"]; n.Imported != keyArtRun || len(n.Outputs) != 1 {
		t.Errorf("key art in the state = %+v", n)
	}
	ref := "sha256:" + hex.EncodeToString(sum[:])
	if n := st.Nodes["asset.variant"]; n.Imported != variantFile || len(n.Outputs) != 1 || n.Outputs[0] != ref {
		t.Errorf("variant in the state = %+v, want output %s", n, ref)
	}
	if got := st.Resources[ref]["layer"].ID; got != variantFile {
		t.Errorf("the state's Layer file for %s = %q, want %s", ref, got, variantFile)
	}

	if out := orc(t, "plan", root); !strings.Contains(out, "No changes. 2 outputs up to date.") {
		t.Errorf("plan after the import:\n%s", out)
	}
}

// TestImportOfTheWrongKindIsRefused refuses a video imported into an image
// asset, naming both.
func TestImportOfTheWrongKindIsRefused(t *testing.T) {
	f := newFake(t)
	root := project(t, f, "")

	const clip = "22222222-2222-2222-2222-888888888888"
	f.files[clip] = &hashedFile{contentType: "video/mp4", body: []byte("a clip"), ready: true}
	write(t, root, "imports.yaml", "version: orc/v1\nkind: Import\nname: key_art\nto: asset.key_art\nid: "+clip+"\n")

	orc(t, "init", "--yes", root)
	cmd := exec.Command("go", "tool", "orc", "build", "--yes", root)
	cmd.Dir = repoRoot()
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the build imported a video into an image asset:\n%s", out)
	}
	if want := "asset.key_art makes image.key_art, but Layer file " + clip + " is video/mp4"; !strings.Contains(string(out), want) {
		t.Errorf("build output lacks %q:\n%s", want, out)
	}
}

func TestPublishToMetaAds(t *testing.T) {
	f := newFake(t)
	root := project(t, f, `, publish: { "meta.*": { account: { ad_account_id: act_1, ad_set_id: "2" }, options: { page_id: "3" }, link: "https://example.com/game" } }`)
	write(t, root, "project.yaml", strings.Replace(readFile(t, root, "project.yaml"), "  generate:\n", "  publish:\n    \"meta.*\": layer\n  generate:\n", 1))
	write(t, root, "copy.yaml", `version: orc/v1
kind: Copy
name: tagline
text: { en: Save the festival }
`)
	deliverable := `version: orc/v1
kind: Deliverable
name: poster
from: asset.key_art
target: meta.feed
matrix: { locale: project.locales }
text: { primary_text: copy.tagline }
`
	write(t, root, "deliverables.yaml", deliverable)
	write(t, root, "targets.yaml", `version: orc-targets/v1
id: meta.feed
network: meta
placement: Feed
media: [image]
text:
  primary_text: { truncates: 125 }
`)

	orc(t, "init", "--yes", root)
	orc(t, "build", "--yes", root)
	if out := orc(t, "publish", "--yes", root); !strings.Contains(out, "Publish complete: 1 published, 0 updated, 0 retired.") {
		t.Fatalf("first publish:\n%s", out)
	}

	f.mu.Lock()
	if len(f.exports) != 1 {
		f.mu.Unlock()
		t.Fatalf("channel exports = %+v", f.exports)
	}
	first := f.exports[0]
	f.mu.Unlock()

	// A paused Meta ad in the configured ad set, under orc's creative name,
	// showing the poster's file in Layer.
	want := map[string]any{"channel": "meta_ads", "placement_key": "meta_ads:generic", "is_published": false, "link": "https://example.com/game"}
	for k, v := range want {
		if first[k] != v {
			t.Errorf("export %s = %v, want %v", k, first[k], v)
		}
	}
	if a := first["account"].(map[string]any); a["ad_account_id"] != "act_1" || a["ad_set_id"] != "2" {
		t.Errorf("export account = %v", a)
	}
	if o := first["options"].(map[string]any); o["page_id"] != "3" {
		t.Errorf("export options = %v", o)
	}
	if c := first["copy_texts"].(map[string]any); c["primary_text"] != "Save the festival" {
		t.Errorf("export copy = %v", c)
	}
	if name, _ := first["name"].(string); !strings.HasPrefix(name, "poster") || !strings.HasSuffix(name, "v1") {
		t.Errorf("export name = %q, want the creative name", name)
	}
	if key, _ := first["idempotency_key"].(string); !strings.HasPrefix(key, "orc-publish-") {
		t.Errorf("idempotency key = %q", key)
	}
	if _, ok := first["replaces_id"]; ok {
		t.Errorf("a first version replaces %v", first["replaces_id"])
	}
	f.mu.Lock()
	ids, _ := first["file_ids"].([]any)
	if len(ids) != 1 || f.files[fmt.Sprint(ids[0])] == nil || !f.files[fmt.Sprint(ids[0])].ready {
		t.Errorf("export file_ids = %v, want the poster uploaded to Layer", ids)
	}
	f.mu.Unlock()

	// orc keeps the channel export as the publication.
	var st struct {
		Published map[string]struct {
			ExternalID string `json:"external_id"`
			URL        string `json:"url"`
			Name       string `json:"name"`
		} `json:"published"`
		Names map[string]struct {
			Name string `json:"name"`
			Of   string `json:"of"`
		} `json:"names"`
	}
	if err := json.Unmarshal([]byte(readFile(t, root, ".orc/state.json")), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Published) != 1 {
		t.Fatalf("the state's publications = %+v", st.Published)
	}
	for id, p := range st.Published {
		if p.ExternalID != exportID(0) || !strings.Contains(p.URL, "adsmanager") {
			t.Errorf("the state's publication of %s = %+v, want export %s", id, p, exportID(0))
		}

		// The ad's name on Meta, with Layer's code, stands for the issued
		// name, so metrics under either match this version.
		shown := p.Name + " [E-00000001]"
		found := false
		for _, n := range st.Names {
			found = found || (n.Name == shown && n.Of == p.Name)
		}
		if !found {
			t.Errorf("the state's names = %+v, want %q as an alias of %q", st.Names, shown, p.Name)
		}
	}

	// Nothing changed: nothing is published again.
	if out := orc(t, "publish", "--yes", root); !strings.Contains(out, "0 to publish, 0 to update, 0 to retire, 0 not ready, 1 up to date.") {
		t.Errorf("publish with nothing changed:\n%s", out)
	}

	// A new version replaces the first: Layer takes the old ad down once the
	// new one is up.
	write(t, root, "assets.yaml", strings.Replace(readFile(t, root, "assets.yaml"), "the yeti at the festival gate", "the yeti at the winter gate", 1))
	orc(t, "build", "--yes", root)
	if out := orc(t, "publish", "--yes", root); !strings.Contains(out, "Publish complete: 0 published, 1 updated, 0 retired.") {
		t.Fatalf("publishing a new version:\n%s", out)
	}
	f.mu.Lock()
	if len(f.exports) != 2 || f.exports[1]["replaces_id"] != exportID(0) {
		t.Errorf("the new version's export = %+v, want it to replace %s", f.exports[len(f.exports)-1], exportID(0))
	}
	if name, _ := f.exports[1]["name"].(string); !strings.HasSuffix(name, "v2") {
		t.Errorf("the new version's name = %q", name)
	}
	f.mu.Unlock()

	// A deliverable that leaves the project is retired: Layer pauses its ad.
	write(t, root, "deliverables.yaml", "")
	if out := orc(t, "publish", "--yes", root); !strings.Contains(out, "1 retired") {
		t.Fatalf("publishing without the poster:\n%s", out)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.retired) != 1 || f.retired[0] != exportID(1) {
		t.Errorf("retired = %v, want the current version %s", f.retired, exportID(1))
	}
}

func TestPublishToGoogleAds(t *testing.T) {
	f := newFake(t)
	const logo = "7f9c2ba4-e88f-4b6a-a1b3-6f1d2c3e4a5b"
	root := project(t, f, `, publish: { "google_ads.*": { account: { customer_id: "3330000000", campaign_id: "72", ad_group_id: "95" }, options: { demand_gen_ad: { business_name: "Cozy Games", descriptions: ["Play free today."] } }, link: "https://example.com/game", logos: ["`+logo+`"] } }`)
	write(t, root, "project.yaml", strings.Replace(readFile(t, root, "project.yaml"), "  generate:\n", "  publish:\n    \"google_ads.*\": layer\n  generate:\n", 1))
	write(t, root, "copy.yaml", `version: orc/v1
kind: Copy
name: tagline
text: { en: Save the festival }
`)
	write(t, root, "deliverables.yaml", `version: orc/v1
kind: Deliverable
name: poster
from: asset.key_art
target: google_ads.demand_gen_square
matrix: { locale: project.locales }
text: { headline: copy.tagline }
`)
	write(t, root, "targets.yaml", `version: orc-targets/v1
id: google_ads.demand_gen_square
network: google_ads
placement: Demand Gen
media: [image]
aspect_ratios: ["1:1"]
text:
  headline: { truncates: 30 }
`)

	orc(t, "init", "--yes", root)
	orc(t, "build", "--yes", root)
	if out := orc(t, "publish", "--yes", root); !strings.Contains(out, "Publish complete: 1 published, 0 updated, 0 retired.") {
		t.Fatalf("publish:\n%s", out)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.exports) != 1 {
		t.Fatalf("channel exports = %+v", f.exports)
	}
	export := f.exports[0]

	// A paused Demand Gen image ad in the configured ad group: the poster in
	// the square slot, then the logo, and the ad's text from orc's copy ahead
	// of the configured defaults.
	if export["channel"] != "google_ads" || export["placement_key"] != "google_ads:demand_gen_image" || export["is_published"] != false {
		t.Errorf("export = %v, want a paused Demand Gen image ad", export)
	}
	if ids, _ := export["file_ids"].([]any); len(ids) != 2 || ids[1] != logo {
		t.Errorf("file_ids = %v, want the poster then the logo", ids)
	}
	options := export["options"].(map[string]any)
	if roles := fmt.Sprint(options["asset_roles"]); roles != "[SQUARE_MARKETING_IMAGE LOGO]" {
		t.Errorf("asset_roles = %s", roles)
	}
	ad := options["demand_gen_ad"].(map[string]any)
	if name, _ := ad["name"].(string); name != export["name"] {
		t.Errorf("the ad's name = %q, want the creative name %q", name, export["name"])
	}
	if fmt.Sprint(ad["headlines"]) != "[Save the festival]" || fmt.Sprint(ad["descriptions"]) != "[Play free today.]" {
		t.Errorf("the ad's text = %v", ad)
	}
	if ad["final_url"] != "https://example.com/game" || ad["business_name"] != "Cozy Games" {
		t.Errorf("the ad's link and business = %v", ad)
	}
}

func TestMetricsFromLayersDailyResults(t *testing.T) {
	f := newFake(t)
	root := project(t, f, `, publish: { "meta.*": { account: { ad_account_id: act_1, ad_set_id: "2" } } }`)
	write(t, root, "project.yaml", strings.Replace(readFile(t, root, "project.yaml"), "  generate:\n",
		"  publish:\n    \"meta.*\": layer\n  metrics:\n    \"meta.*\": layer\n  generate:\n", 1))
	write(t, root, "deliverables.yaml", `version: orc/v1
kind: Deliverable
name: poster
from: asset.key_art
target: meta.feed
matrix: { locale: project.locales }
`)
	write(t, root, "targets.yaml", `version: orc-targets/v1
id: meta.feed
network: meta
placement: Feed
media: [image]
`)

	orc(t, "init", "--yes", root)
	orc(t, "build", "--yes", root)
	orc(t, "publish", "--yes", root)

	// The publisher reports the name Layer gave the ad, so orc keeps it as
	// the creative name's alias, keyed as orc compares names.
	var st struct {
		Names map[string]struct {
			Of string `json:"of"`
		} `json:"names"`
	}
	if err := json.Unmarshal([]byte(readFile(t, root, ".orc/state.json")), &st); err != nil {
		t.Fatal(err)
	}
	var alias string
	for name, n := range st.Names {
		if n.Of != "" {
			alias = name
		}
	}
	if !strings.HasSuffix(strings.ToLower(alias), " [e-00000001]") {
		t.Errorf("the state's names = %+v, want the coded name as an alias", st.Names)
	}

	since := time.Now().UTC().AddDate(0, 0, -40).Format(time.DateOnly)
	out := orc(t, "metrics", "import", "--since", since, root)
	if !strings.Contains(out, "3 rows for 2 names") || !strings.Contains(out, "3 matched a published creative, 0 did not") {
		t.Errorf("metrics import:\n%s", out)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.resultSpans) != 2 {
		t.Errorf("results read in %v, want two spans of 31 days at most", f.resultSpans)
	}
	for _, span := range f.resultSpans {
		s, _ := time.Parse(time.DateOnly, span[0])
		u, _ := time.Parse(time.DateOnly, span[1])
		if days := int(u.Sub(s).Hours()/24) + 1; days > 31 {
			t.Errorf("span %v covers %d days", span, days)
		}
	}
}

func TestPublishWithoutADestinationIsRefused(t *testing.T) {
	f := newFake(t)
	root := project(t, f, "")
	write(t, root, "project.yaml", strings.Replace(readFile(t, root, "project.yaml"), "  generate:\n", "  publish:\n    \"meta.*\": layer\n  generate:\n", 1))
	write(t, root, "deliverables.yaml", `version: orc/v1
kind: Deliverable
name: poster
from: asset.key_art
target: meta.feed
`)
	write(t, root, "targets.yaml", `version: orc-targets/v1
id: meta.feed
network: meta
placement: Feed
media: [image]
`)

	orc(t, "init", "--yes", root)
	orc(t, "build", "--yes", root)

	cmd := exec.Command("go", "tool", "orc", "publish", "--yes", root)
	cmd.Dir = repoRoot()
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), `config.publish has no destination for meta.feed`) {
		t.Errorf("publish with no destination: err = %v\n%s", err, out)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.exports) != 0 {
		t.Errorf("exports = %+v, want none", f.exports)
	}
}
