package server

import (
	"bytes"
	"io/fs"
	"net/http"
	"testing"

	"github.com/gofiber/contrib/v3/swaggo"
	"github.com/gofiber/fiber/v3"
	swaggerfiles "github.com/swaggo/files/v2"
	"github.com/valyala/fasthttp"
)

// serveReference runs one request through the application without a socket.
func serveReference(app *fiber.App, method, path string) *fasthttp.Response {
	var request fasthttp.Request
	request.Header.SetMethod(method)
	request.SetRequestURI(path)
	var ctx fasthttp.RequestCtx
	ctx.Init(&request, nil, nil)
	app.Handler()(&ctx)
	return &ctx.Response
}

// TestReferenceFilesAreShared needs no more memory for many readers of a file
// than for one, whichever way they write its path.
func TestReferenceFilesAreShared(t *testing.T) {
	app := newTestApp(t, defaultConfig(t), nil, nil)
	for name, paths := range map[string][]string{
		"doc.json":                 {"doc.json", "doc.json/", "./doc.json", "DOC.json"},
		"swagger-ui.css":           {"swagger-ui.css", "swagger-ui%2Ecss/"},
		"swagger-ui-bundle.js":     {"swagger-ui-bundle.js", "swagger-ui-bundle.js?v=1", "a/../swagger-ui-bundle.js", "%2E/swagger-ui-bundle.js"},
		"swagger-ui-bundle.js.map": {"swagger-ui-bundle.js.map", "/swagger-ui-bundle.js.map", "//swagger-ui-bundle.js.map", "swagger-ui-bundle.js.map/", "swagger-ui-bundle.js.map//", "./swagger-ui-bundle.js.map"},
	} {
		shared := serveReference(app, http.MethodGet, "/swagger/"+name).Body()
		for _, path := range paths {
			body := serveReference(app, http.MethodGet, "/swagger/"+path).Body()
			if len(body) == 0 || len(body) != len(shared) || &body[0] != &shared[0] {
				t.Errorf("%s: an answer of %d bytes does not share the %d of %s", path, len(body), len(shared), name)
			}
		}
	}
}

// TestReferenceFilesKeepTheirAnswers compares each file, and paths that name no
// file, with the answers of the library.
func TestReferenceFilesKeepTheirAnswers(t *testing.T) {
	app := newTestApp(t, defaultConfig(t), nil, nil)
	library := fiber.New()
	library.Get("/swagger/*", swaggo.New(swaggo.Config{Title: "AxiomEngine API", ValidatorUrl: "none"}))
	entries, err := fs.ReadDir(swaggerfiles.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	other := []string{"", "missing.js", "./swagger-ui.css", "a/../swagger-ui.css", "swagger-ui%2Ecss", "swagger-ui.css/", "/swagger-ui.css", "swagger-ui%2Ecss/", "/swagger-ui%2Ecss", "/index.html", "/doc.json", "x/swagger-ui.css"}
	paths := make([]string, len(entries), len(entries)+len(other))
	for i, entry := range entries {
		paths[i] = entry.Name()
	}
	paths = append(paths, other...)
	for _, name := range paths {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			got, want := serveReference(app, method, "/swagger/"+name), serveReference(library, method, "/swagger/"+name)
			if got.StatusCode() != want.StatusCode() {
				t.Errorf("%s %q: status %d, want %d", method, name, got.StatusCode(), want.StatusCode())
				continue
			}
			if want.StatusCode() != http.StatusOK {
				continue
			}
			if contentType := got.Header.ContentType(); !bytes.Equal(contentType, want.Header.ContentType()) {
				t.Errorf("%s %q: content type %q, want %q", method, name, contentType, want.Header.ContentType())
			}
			if !bytes.Equal(got.Body(), want.Body()) {
				t.Errorf("%s %q: %d bytes differ from the %d of the library", method, name, len(got.Body()), len(want.Body()))
			}
		}
	}
}
