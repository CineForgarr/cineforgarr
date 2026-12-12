// Package webui embeds the built operator interface (web/ → dist/). The
// committed dist is produced by `npm run build` in web/; Go builds never
// need Node.
package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// FS returns the built interface rooted at its index.html.
func FS() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
