// Package web holds the dashboard's static files. They are compiled into the
// binary with go:embed, so the app ships as a single executable.
package web

import (
	"embed"
	"io/fs"
)

//go:embed static
var files embed.FS

// Static returns the dashboard files with the "static/" prefix removed,
// so static/index.html is served at /index.html (and at /).
func Static() fs.FS {
	sub, err := fs.Sub(files, "static")
	if err != nil {
		panic(err) // only possible if the embed directive above is wrong
	}
	return sub
}
