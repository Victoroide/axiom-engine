package server

import (
	"bytes"
	"io/fs"
	"path"
	"strings"
	"sync"

	"github.com/gofiber/contrib/v3/swaggo"
	"github.com/gofiber/fiber/v3"
	swaggerfiles "github.com/swaggo/files/v2"

	"github.com/Victoroide/axiom-engine/docs"
)

// registerReference serves the API reference. All requests for a file share one
// copy of it.
func registerReference(app *fiber.App) {
	app.Use("/swagger", func(c fiber.Ctx) error {
		c.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; font-src 'self'; base-uri 'none'; form-action 'self'")
		return c.Next()
	})
	// ReadDoc mutates its receiver; render a private copy once before serving.
	spec := *docs.SwaggerInfo
	specJSON := []byte(spec.ReadDoc())
	app.Get("/swagger/doc.json", func(c fiber.Ctx) error { return c.Type("json").Send(specJSON) })
	files := referenceFiles()
	page := swaggo.New(swaggo.Config{Title: "AxiomEngine API", ValidatorUrl: "none"})
	app.Get("/swagger/*", func(c fiber.Ctx) error {
		// Find the file by the rules of the library, so that each way to write its
		// path gets the shared copy.
		name := strings.TrimPrefix(path.Clean("/"+c.Params("*")), "/")
		if read, ok := files[name]; ok && !lastSegmentEscaped(c.Request().URI().PathOriginal()) {
			if data, err := read(); err == nil {
				return c.Type(strings.TrimPrefix(path.Ext(name), ".")).Send(data)
			}
		}
		return page(c)
	})
}

// lastSegmentEscaped reports a path for which the library knows no file.
func lastSegmentEscaped(raw []byte) bool {
	return bytes.IndexByte(raw[bytes.LastIndexByte(raw, '/')+1:], '%') >= 0
}

// referenceFiles maps each file of the page to a function that reads it on its
// first request. The library renders index.html itself.
func referenceFiles() map[string]func() ([]byte, error) {
	files := make(map[string]func() ([]byte, error))
	entries, _ := fs.ReadDir(swaggerfiles.FS, ".") // Embedded, so it does not fail.
	for _, entry := range entries {
		if name := entry.Name(); name != "index.html" {
			files[name] = sync.OnceValues(func() ([]byte, error) { return fs.ReadFile(swaggerfiles.FS, name) })
		}
	}
	return files
}
