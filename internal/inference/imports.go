package inference

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// ImportID reads the ID an Import declaration gives: a Layer inference ID or
// file ID, both UUIDs.
func ImportID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(strings.TrimSpace(raw))
	if err != nil {
		return uuid.Nil, &InputError{Err: fmt.Errorf("%q is not a Layer inference or file ID", raw)}
	}

	return id, nil
}

// CheckImported refuses a file whose media type is not what the asset's
// modality makes: an image imported into a video.* asset, say. A 3D asset
// takes any file that is not an image, a video or audio.
func CheckImported(node, recipe, file, mediaType string) error {
	modality, err := Modality(recipe)
	if err != nil {
		return err
	}

	kind, _, _ := strings.Cut(mediaType, "/")
	media := kind == "image" || kind == "video" || kind == "audio"

	fits := kind == modality
	if modality == "three_d" || modality == "world" || modality == "shader" {
		fits = !media
	}
	if fits {
		return nil
	}

	return &InputError{Err: fmt.Errorf("%s makes %s, but Layer file %s is %s: import a file of that kind", node, recipe, file, mediaType)}
}
