// Package e2e runs the plugin inside orc against a fake of Layer's API and of
// Google Cloud Storage: orc init, then orc build, then orc plan.
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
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
	apiAuth    []string
	uploads    []upload
	polls      map[string]int
}

type upload struct {
	body          string
	contentLength int64
	auth          string
}

func newFake(t *testing.T) *fakeLayer {
	f := &fakeLayer{polls: map[string]int{}}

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
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	storage.HandleFunc("GET /media/{id}", func(w http.ResponseWriter, r *http.Request) {
		// A PNG signature, so orc reads the stored output as an image.
		w.Header().Set("Content-Type", "image/png")
		fmt.Fprintf(w, "\x89PNG\r\n\x1a\ngenerated %s", r.PathValue("id"))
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
		file := fmt.Sprintf("22222222-2222-2222-2222-%012d", len(f.uploads)+len(f.inferences)*10+1)
		f.mu.Unlock()

		writeJSON(w, 201, map[string]any{
			"file_id": file, "upload_url": f.storageURL() + "/upload/" + file, "content_type": req["content_type"],
			"upload_headers": map[string]string{"x-goog-resumable": "start", "Content-Type": fmt.Sprint(req["content_type"])},
		})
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
		f.inferences = append(f.inferences, req)
		id := fmt.Sprintf("33333333-3333-3333-3333-%012d", len(f.inferences))
		f.mu.Unlock()

		writeJSON(w, 202, map[string]any{
			"inference_id": id, "status": "in_progress", "poll_interval_seconds": 1, "created_at": "2026-12-16T00:00:00Z",
			"base_model_id": req["base_model_id"], "reference_set_contributions": []any{}, "reference_sets_degraded": false, "expected_events": []any{},
		})
	})
	api.HandleFunc("GET /v2/workspaces/{ws}/inferences/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.recordAuth(r)
		id := r.PathValue("id")

		f.mu.Lock()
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

	f.api = httptest.NewServer(api)
	f.storage = httptest.NewServer(storage)
	t.Cleanup(f.api.Close)
	t.Cleanup(f.storage.Close)

	return f
}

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
  build:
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
	if g := keyArt["guidance_files"].([]any); g[0].(map[string]any)["type"] != "reference_image" {
		t.Errorf("key art guidance = %v", g)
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
	defer f.mu.Unlock()
	if len(f.inferences) != 0 {
		t.Errorf("%d runs were submitted above the limit", len(f.inferences))
	}
}
