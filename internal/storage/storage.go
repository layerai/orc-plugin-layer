// Package storage maps orc's content-addressed store onto Layer files: an
// orc reference, sha256:<hex>, is a Layer file uploaded with that SHA-256,
// which Layer verifies. orc keeps the file's ID and passes it back; a file
// counts only when Layer reports the hash and project orc expects.
package storage

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

// MaxBatch is the most files Layer reads by ID in one request.
const MaxBatch = 1000

// DefaultMediaType is what a file whose type orc did not name is uploaded as.
// Layer stores a type it does not process as uploaded, when the upload names
// its hash and project.
const DefaultMediaType = "application/octet-stream"

var hexSum = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Hash returns the SHA-256 an orc reference names.
func Hash(ref string) (string, error) {
	sum, ok := strings.CutPrefix(ref, "sha256:")
	if !ok || !hexSum.MatchString(sum) {
		return "", fmt.Errorf("%q is not an orc store reference (sha256:<64 lowercase hex>)", ref)
	}

	return sum, nil
}

// Ref returns the orc reference of a SHA-256.
func Ref(sum string) string {
	return "sha256:" + sum
}

// File is what Layer reports of a file that a match depends on.
type File struct {
	ID      uuid.UUID
	SHA256  string
	Project uuid.UUID
}

// Wanted is the files orc asked about, by the Layer file ID it holds for
// each.
type Wanted struct {
	ids  []uuid.UUID
	refs map[uuid.UUID]string
}

// Add asks about the file with this reference. A file with no Layer ID, or
// one that is not a UUID, is left out: orc has not stored it in Layer.
func (w *Wanted) Add(ref, id string) error {
	if _, err := Hash(ref); err != nil {
		return err
	}

	u, err := uuid.Parse(id)
	if err != nil {
		return nil
	}
	if w.refs == nil {
		w.refs = map[uuid.UUID]string{}
	}
	if _, ok := w.refs[u]; !ok {
		w.ids = append(w.ids, u)
		w.refs[u] = ref
	}

	return nil
}

// Batches returns the IDs to read, in batches Layer reads in one request
// each.
func (w *Wanted) Batches() [][]uuid.UUID {
	var batches [][]uuid.UUID
	for ids := w.ids; len(ids) > 0; {
		n := min(len(ids), MaxBatch)
		batches = append(batches, ids[:n])
		ids = ids[n:]
	}

	return batches
}

// Match returns the reference of a file Layer reported, when it is one orc
// asked about, it holds the content that reference names, and it is filed
// in project. An ID that now names other content, or a file moved out of the
// project, does not count, and orc uploads the file again.
func (w *Wanted) Match(f File, project uuid.UUID) (string, bool) {
	ref, ok := w.refs[f.ID]
	if !ok || f.Project != project {
		return "", false
	}

	sum, _ := Hash(ref)

	return ref, f.SHA256 == sum
}

// Stored reports whether a file in this processing status holds its bytes:
// processing or ready. An upload that never finished, or failed Layer's hash
// check, holds none.
func Stored(status string) bool {
	return status == "processing" || status == "ready"
}

// MediaType returns what to upload a file as.
func MediaType(mediaType string) string {
	if mediaType == "" {
		return DefaultMediaType
	}

	return mediaType
}
