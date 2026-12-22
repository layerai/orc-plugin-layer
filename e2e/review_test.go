package e2e

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

// orcExit runs orc and returns its output and exit code, for commands that
// may stop short, such as a build that waits for a review.
func orcExit(t *testing.T, args ...string) (string, int) {
	t.Helper()

	cmd := exec.Command("go", append([]string{"tool", "orc"}, args...)...)
	cmd.Dir = repoRoot()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()

	var exit *exec.ExitError
	switch {
	case err == nil:
		return out.String(), 0
	case errors.As(err, &exit):
		return out.String(), exit.ExitCode()
	}
	t.Fatalf("orc %s: %v\n%s", strings.Join(args, " "), err, out.String())

	return "", 0
}

// reviewProject is the test project with the key art approved by a person in
// the Layer project.
func reviewProject(t *testing.T, f *fakeLayer) string {
	t.Helper()

	root := project(t, f, fmt.Sprintf(", project: %q", layerProject))
	write(t, root, "assets.yaml", strings.Replace(readFile(t, root, "assets.yaml"),
		"uses: [entity.yeti]\n", "uses: [entity.yeti]\nreview: approve\n", 1))

	return root
}

// waits builds and checks that orc stops at a review, as it does when nobody
// is at a terminal to wait.
func waits(t *testing.T, root string) string {
	t.Helper()

	out, code := orcExit(t, "build", "--yes", "--input=never", root)
	if code != 3 {
		t.Fatalf("build exited %d, want 3 for a review it waits on:\n%s", code, out)
	}

	return out
}

func TestApprovingAnAssetInLayer(t *testing.T) {
	f := newFake(t)
	root := reviewProject(t, f)
	orc(t, "init", "--yes", root)

	// The key art is made, then offered in a slot in the project, in the
	// session its run went to. The variant waits for it.
	out := waits(t, root)
	f.mu.Lock()
	if len(f.inferences) != 1 || len(f.slots) != 1 {
		t.Fatalf("after the first build: %d runs and %d slots, want 1 and 1:\n%s", len(f.inferences), len(f.slots), out)
	}
	slot := *f.slots[0]
	f.mu.Unlock()
	keyArt := "33333333-3333-3333-3333-000000000001"
	if slot.project != layerProject || slot.label != "asset.key_art" || slot.session != "55555555-5555-5555-5555-555555555555" ||
		len(slot.candidates) != 1 || slot.candidates[0] != keyArt || !strings.HasPrefix(slot.ref, "review/"+keyArt+"/") {
		t.Errorf("slot = %+v", slot)
	}
	link := "https://layer.test/e2e/sessions/55555555-5555-5555-5555-555555555555"
	if !strings.Contains(out, link) || !strings.Contains(out, "Approve asset.key_art in Layer") {
		t.Errorf("the build does not send people to the slot:\n%s", out)
	}

	// Until a person approves, building again runs nothing and opens no
	// other slot.
	waits(t, root)
	f.mu.Lock()
	if len(f.inferences) != 1 || len(f.slots) != 1 {
		t.Errorf("waiting again: %d runs and %d slots, want 1 and 1", len(f.inferences), len(f.slots))
	}
	f.mu.Unlock()

	// Once a person approves the key art, the variant is built from it.
	f.fill(0, keyArt)
	if out := orc(t, "build", "--yes", "--input=never", root); !strings.Contains(out, "Build complete") {
		t.Fatalf("build after the approval:\n%s", out)
	}
	f.mu.Lock()
	if len(f.inferences) != 2 {
		t.Errorf("after the approval: %d runs, want the variant's too", len(f.inferences))
	}
	f.mu.Unlock()
	if out := orc(t, "plan", root); !strings.Contains(out, "No changes.") {
		t.Errorf("plan after the approval:\n%s", out)
	}
	if st := readFile(t, root, ".orc/state.json"); !strings.Contains(st, reviewer) {
		t.Errorf("the state does not say who approved the key art:\n%s", st)
	}
}

func TestApprovingAnotherFileBuildsFromIt(t *testing.T) {
	f := newFake(t)
	root := reviewProject(t, f)
	orc(t, "init", "--yes", root)
	waits(t, root)

	// A person made another key art in the session and approved that one.
	other := "33333333-3333-3333-3333-000000000042"
	f.fill(0, other)
	orc(t, "build", "--yes", "--input=never", root)

	// The variant starts from the file the person approved.
	f.mu.Lock()
	defer f.mu.Unlock()
	var uploaded bool
	for _, u := range f.uploads {
		uploaded = uploaded || strings.Contains(u.body, "generated "+other)
	}
	if !uploaded || len(f.inferences) != 2 {
		t.Errorf("the variant was not built from the approved file: %d runs, uploads %+v", len(f.inferences), f.uploads)
	}
}

func TestACanceledReviewFailsTheAsset(t *testing.T) {
	f := newFake(t)
	root := reviewProject(t, f)
	orc(t, "init", "--yes", root)
	waits(t, root)

	f.mu.Lock()
	f.slots[0].status = "canceled"
	f.mu.Unlock()

	out, code := orcExit(t, "build", "--yes", "--input=never", root)
	if code != 1 || !strings.Contains(out, "canceled in Layer") {
		t.Errorf("build after the slot was canceled exited %d:\n%s", code, out)
	}
}

func TestAReviewNeedsALayerProject(t *testing.T) {
	f := newFake(t)
	root := project(t, f, "")
	write(t, root, "assets.yaml", strings.Replace(readFile(t, root, "assets.yaml"),
		"uses: [entity.yeti]\n", "uses: [entity.yeti]\nreview: approve\n", 1))
	orc(t, "init", "--yes", root)

	out, code := orcExit(t, "build", "--yes", "--input=never", root)
	if code != 1 || !strings.Contains(out, "config.project") {
		t.Errorf("build exited %d:\n%s", code, out)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.inferences) != 0 {
		t.Errorf("%d runs started for an asset whose review Layer cannot run", len(f.inferences))
	}
}

func TestAReviewOfABuiltAssetOffersItsFiles(t *testing.T) {
	f := newFake(t)
	root := project(t, f, fmt.Sprintf(", project: %q", layerProject))
	orc(t, "init", "--yes", root)
	orc(t, "build", "--yes", root)

	// The key art gains a review: its file is offered in a new session,
	// and nothing is generated again.
	write(t, root, "assets.yaml", strings.Replace(readFile(t, root, "assets.yaml"),
		"uses: [entity.yeti]\n", "uses: [entity.yeti]\nreview: approve\n", 1))
	if out := orc(t, "plan", root); !strings.Contains(out, "review") {
		t.Errorf("plan:\n%s", out)
	}
	waits(t, root)

	f.mu.Lock()
	if len(f.inferences) != 2 || len(f.slots) != 1 || len(f.sessions) != 1 {
		t.Fatalf("%d runs, %d slots, %d sessions; want 2, 1 and 1", len(f.inferences), len(f.slots), len(f.sessions))
	}
	slot, session := *f.slots[0], f.sessions[0]
	f.mu.Unlock()
	if len(slot.candidates) != 1 || slot.session != "99999999-9999-9999-9999-000000000001" || !strings.HasPrefix(slot.ref, "orc/") {
		t.Errorf("slot = %+v", slot)
	}
	if session["name"] != "Review asset.key_art" || session["project_id"] != layerProject {
		t.Errorf("session = %v", session)
	}

	// Approving the same file builds nothing again.
	f.fill(0, slot.candidates[0])
	orc(t, "build", "--yes", "--input=never", root)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.inferences) != 2 {
		t.Errorf("approving the file it had ran %d more", len(f.inferences)-2)
	}
}

func TestDroppingAReviewCancelsItsSlot(t *testing.T) {
	f := newFake(t)
	root := project(t, f, fmt.Sprintf(", project: %q", layerProject))
	orc(t, "init", "--yes", root)
	orc(t, "build", "--yes", root)

	assets := readFile(t, root, "assets.yaml")
	write(t, root, "assets.yaml", strings.Replace(assets, "uses: [entity.yeti]\n", "uses: [entity.yeti]\nreview: approve\n", 1))
	waits(t, root)

	write(t, root, "assets.yaml", assets)
	orc(t, "build", "--yes", "--input=never", root)

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.slots[0].status != "canceled" {
		t.Errorf("slot = %+v, want it canceled once the asset asks for no review", *f.slots[0])
	}
}
