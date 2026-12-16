// Package storage maps orc's content-addressed store onto Layer files: an
// orc reference, sha256:<hex>, is a Layer file uploaded with that SHA-256,
// which Layer verifies and then finds by lookup.
package storage

import (
	"fmt"
	"regexp"
	"strings"
)

// MaxLookup is the most hashes Layer looks up in one request.
const MaxLookup = 1000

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

// Hashes returns the SHA-256 of every reference, in batches Layer looks up
// in one request each.
func Hashes(refs []string) ([][]string, error) {
	var batches [][]string
	var batch []string

	for _, ref := range refs {
		sum, err := Hash(ref)
		if err != nil {
			return nil, err
		}

		batch = append(batch, sum)
		if len(batch) == MaxLookup {
			batches = append(batches, batch)
			batch = nil
		}
	}
	if len(batch) > 0 {
		batches = append(batches, batch)
	}

	return batches, nil
}

// MediaType returns what to upload a file as.
func MediaType(mediaType string) string {
	if mediaType == "" {
		return DefaultMediaType
	}

	return mediaType
}
