// Package widgets holds the browser files that belong to no Go module: the
// shared look, bittle.css, the table widget, and the chat and compose
// widgets (chat.js, chat.css, compose.js), which have no Go side. Handler
// serves them together with the files of the modules an application picks (web.Widgets and the
// like) under one path, so the files can name each other.
package widgets

import (
	"embed"
	"errors"
	"io/fs"
	"net/http"
)

//go:embed bittle.css table.js chat.js chat.css compose.js
var Files embed.FS

// Handler serves Files and then each of more, the first that has a file
// winning. Mount it with http.StripPrefix. It lists no folders.
func Handler(more ...fs.FS) http.Handler {
	return http.FileServerFS(union(append([]fs.FS{Files}, more...)))
}

type union []fs.FS

func (u union) Open(name string) (fs.File, error) {
	for _, f := range u {
		file, err := f.Open(name)
		if err == nil {
			if st, err := file.Stat(); err == nil && st.IsDir() {
				file.Close()
				continue // no listings, and a folder in one never hides a file in another
			}
			return file, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	return nil, fs.ErrNotExist
}
