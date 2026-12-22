package links

import (
	"testing"

	"github.com/google/uuid"
)

func TestWebRoot(t *testing.T) {
	for base, want := range map[string]string{
		"https://api.app.layer.ai/api":  "https://layer.ai",
		"https://api.app.layer.ai":      "https://layer.ai",
		"https://api.dev2.layer.ai/api": "https://dev2.layer.ai",
	} {
		if got, ok := WebRoot(base); !ok || got != want {
			t.Errorf("WebRoot(%q) = %q, %v; want %q", base, got, ok, want)
		}
	}

	for _, base := range []string{
		"http://api.app.layer.ai/api",
		"http://127.0.0.1:8080/api",
		"https://localhost/api",
		"https://api.app.layer.ai:8443/api",
		"https://app.layer.ai/api",
		"https://api.layer.ai/api",
		"https://api.a.b.layer.ai/api",
		"https://api.app.layer.ai.example.com/api",
		"https://api.example.com/api",
		"::not a url",
		"",
	} {
		if got, ok := WebRoot(base); ok {
			t.Errorf("WebRoot(%q) = %q, want none", base, got)
		}
	}
}

func TestAppLinks(t *testing.T) {
	id := uuid.MustParse("7d0f4b8e-3c1a-4d5e-9f60-1a2b3c4d5e6f")
	app := New("https://layer.ai/", "acme-studio")

	for name, tc := range map[string]struct{ got, want string }{
		"file":          {app.File(id), "https://layer.ai/acme-studio/library?preview=" + id.String()},
		"reference set": {app.ReferenceSet(id), "https://layer.ai/acme-studio/reference-sets?preview=" + id.String()},
		"session":       {app.Session(id), "https://layer.ai/acme-studio/sessions/" + id.String()},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", name, tc.got, tc.want)
		}
	}

	if got := New("https://layer.ai", "a b/c").Session(id); got != "https://layer.ai/a%20b%2Fc/sessions/"+id.String() {
		t.Errorf("an unusual slug is not escaped: %q", got)
	}
}

func TestNoLinksWithoutAppOrID(t *testing.T) {
	id := uuid.New()

	for name, app := range map[string]App{
		"zero":    {},
		"no root": New("", "acme"),
		"no slug": New("https://layer.ai", ""),
	} {
		if got := app.File(id) + app.ReferenceSet(id) + app.Session(id); got != "" {
			t.Errorf("%s: made %q", name, got)
		}
	}

	app := New("https://layer.ai", "acme")
	if got := app.File(uuid.Nil) + app.ReferenceSet(uuid.Nil) + app.Session(uuid.Nil); got != "" {
		t.Errorf("a nil ID made %q", got)
	}
}
