package inference

import (
	"strings"
	"testing"
)

func TestImportID(t *testing.T) {
	if _, err := ImportID(" 33333333-3333-3333-3333-000000000001 "); err != nil {
		t.Errorf("a UUID: %v", err)
	}
	if _, err := ImportID("key_art.png"); err == nil || !strings.Contains(err.Error(), `"key_art.png" is not a Layer inference or file ID`) {
		t.Errorf("a file name: %v", err)
	}
}

func TestCheckImported(t *testing.T) {
	for _, c := range []struct {
		recipe, mediaType string
		ok                bool
	}{
		{"image.key_art", "image/png", true},
		{"video.ua", "video/mp4", true},
		{"audio.vo", "audio/mpeg", true},
		{"3d.prop", "model/gltf-binary", true},
		{"three_d.prop", "model/gltf-binary", true},
		{"world.create", "application/octet-stream", true},
		{"world.create", "image/png", false},
		{"image.key_art", "video/mp4", false},
		{"video.ua", "image/png", false},
		{"3d.prop", "image/png", false},
	} {
		err := CheckImported("asset.x", c.recipe, "f1", c.mediaType)
		if (err == nil) != c.ok {
			t.Errorf("%s into %s: %v", c.mediaType, c.recipe, err)
		}
	}

	err := CheckImported("asset.cover", "image.cover", "f1", "video/mp4")
	if err == nil || err.Error() != "asset.cover makes image.cover, but Layer file f1 is video/mp4: import a file of that kind" {
		t.Errorf("error = %v", err)
	}
}
