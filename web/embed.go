package web

import (
	"embed"
	"io/fs"
)

// FS holds the embedded built frontend assets under dist/.
//
//go:embed all:dist
var FS embed.FS

// StaticFS returns a sub-filesystem rooted at dist/.
func StaticFS() (fs.FS, error) {
	return fs.Sub(FS, "dist")
}
