package storage

import (
	"fmt"
	"strings"
	"testing"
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

func TestHashesBatchesLookups(t *testing.T) {
	refs := make([]string, MaxLookup+1)
	for i := range refs {
		refs[i] = fmt.Sprintf("sha256:%064x", i)
	}

	batches, err := Hashes(refs)
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 2 || len(batches[0]) != MaxLookup || len(batches[1]) != 1 {
		t.Fatalf("batches of %d refs: %d batches", len(refs), len(batches))
	}

	if _, err := Hashes([]string{refs[0], "nope"}); err == nil {
		t.Error("a bad reference was accepted")
	}
}

func TestMediaType(t *testing.T) {
	if MediaType("") != DefaultMediaType || MediaType("image/png") != "image/png" {
		t.Error("MediaType")
	}
}
