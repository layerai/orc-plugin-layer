package storage

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestHash(t *testing.T) {
	sum := strings.Repeat("ab", 32)

	if got, err := Hash("sha256:" + sum); err != nil || got != sum {
		t.Errorf("Hash = %q, %v", got, err)
	}
	if Ref(sum) != "sha256:"+sum {
		t.Errorf("Ref = %q", Ref(sum))
	}

	for _, bad := range []string{sum, "sha256:" + strings.ToUpper(sum), "sha256:abc", "md5:" + sum, ""} {
		if _, err := Hash(bad); err == nil {
			t.Errorf("Hash(%q) accepted it", bad)
		}
	}
}

func TestWantedBatchesIDs(t *testing.T) {
	var w Wanted
	for i := range MaxBatch + 1 {
		if err := w.Add(fmt.Sprintf("sha256:%064x", i), uuid.NewString()); err != nil {
			t.Fatal(err)
		}
	}

	// No ID, or one that is not Layer's, is not read.
	for _, id := range []string{"", "not-a-uuid"} {
		if err := w.Add(fmt.Sprintf("sha256:%064x", 0), id); err != nil {
			t.Fatal(err)
		}
	}

	batches := w.Batches()
	if len(batches) != 2 || len(batches[0]) != MaxBatch || len(batches[1]) != 1 {
		t.Fatalf("batches of %d IDs: %d batches", MaxBatch+1, len(batches))
	}

	if err := w.Add("nope", uuid.NewString()); err == nil {
		t.Error("a bad reference was accepted")
	}
}

func TestMatchChecksContentAndProject(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	id, project := uuid.New(), uuid.New()

	var w Wanted
	if err := w.Add(Ref(sum), id.String()); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name string
		file File
		want bool
	}{
		{"the file", File{ID: id, SHA256: sum, Project: project}, true},
		{"other content", File{ID: id, SHA256: strings.Repeat("cd", 32), Project: project}, false},
		{"no hash", File{ID: id, Project: project}, false},
		{"another project", File{ID: id, SHA256: sum, Project: uuid.New()}, false},
		{"another file", File{ID: uuid.New(), SHA256: sum, Project: project}, false},
	} {
		ref, ok := w.Match(c.file, project)
		if ok != c.want || (ok && ref != Ref(sum)) {
			t.Errorf("%s: Match = %q, %v; want %v", c.name, ref, ok, c.want)
		}
	}
}

func TestStored(t *testing.T) {
	for status, want := range map[string]bool{"ready": true, "processing": true, "uploading": false, "failed": false} {
		if Stored(status) != want {
			t.Errorf("Stored(%q) = %v", status, !want)
		}
	}
}

func TestMediaType(t *testing.T) {
	if MediaType("") != DefaultMediaType || MediaType("image/png") != "image/png" {
		t.Error("MediaType")
	}
}
