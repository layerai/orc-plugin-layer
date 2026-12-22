// Package links makes the URLs where a person opens what the plugin made in
// Layer's web app: a file, a reference set, or the session a generation ran
// in. orc keeps them beside the resources the plugin reports and shows them
// as links in its report.
//
// The app names a workspace by its slug in the path, so a link needs the
// slug as well as the IDs the plugin has. Each URL follows a route of the
// app: /{slug}/library?preview={file}, /{slug}/reference-sets?preview={set}
// and /{slug}/sessions/{session}.
package links

import (
	"net/url"
	"strings"

	"github.com/google/uuid"
)

// prodSubdomain is the stack whose web app is at the apex, layer.ai. Every
// other stack's app is at its own name, <stack>.layer.ai.
const prodSubdomain = "app"

// WebRoot returns the origin of the web app that goes with a Layer API base
// URL, such as https://layer.ai for https://api.app.layer.ai/api. A base URL
// that is not a Layer stack's API over https has none, and its resources go
// without links.
func WebRoot(baseURL string) (string, bool) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme != "https" || u.Port() != "" {
		return "", false
	}

	rest, ok := strings.CutPrefix(u.Hostname(), "api.")
	if !ok {
		return "", false
	}
	stack, ok := strings.CutSuffix(rest, ".layer.ai")
	if !ok || stack == "" || strings.Contains(stack, ".") {
		return "", false
	}

	if stack == prodSubdomain {
		return "https://layer.ai", true
	}

	return "https://" + stack + ".layer.ai", true
}

// App is one workspace in Layer's web app. Its zero value makes no links.
type App struct {
	root      string
	workspace string
}

// New returns the app at root for the workspace with this slug. An empty
// root or slug makes no links.
func New(root, slug string) App {
	if root == "" || slug == "" {
		return App{}
	}

	return App{root: strings.TrimSuffix(root, "/"), workspace: url.PathEscape(slug)}
}

// File returns where a person opens a file: the library, with the file open.
func (a App) File(id uuid.UUID) string {
	return a.page("library", "preview", id)
}

// ReferenceSet returns where a person opens a reference set: the workspace's
// reference sets, with the set open.
func (a App) ReferenceSet(id uuid.UUID) string {
	return a.page("reference-sets", "preview", id)
}

// Session returns the page of a session, where its generations show.
func (a App) Session(id uuid.UUID) string {
	if a.root == "" || id == uuid.Nil {
		return ""
	}

	return a.root + "/" + a.workspace + "/sessions/" + id.String()
}

func (a App) page(path, param string, id uuid.UUID) string {
	if a.root == "" || id == uuid.Nil {
		return ""
	}

	return a.root + "/" + a.workspace + "/" + path + "?" + url.Values{param: {id.String()}}.Encode()
}
