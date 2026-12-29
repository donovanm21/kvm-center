// Package novnc serves noVNC, the VNC client of the console pages, so that
// a console needs no other server than ours. package/ holds unmodified files
// of the npm package @novnc/novnc 1.4.0 (MPL 2.0, see LICENSE.txt there). To
// update it, replace the files, the version in Path and the sum in the test.
package novnc

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
)

//go:embed package
var embedded embed.FS

// Path is where Handler expects its requests. It has the version of noVNC, so
// that browsers may keep the files.
const Path = "/novnc/1.4.0/"

// Script is the module that the console pages import.
const Script = Path + "core/rfb.js"

// Handler serves the scripts. They are public, like the npm package.
func Handler() http.Handler {
	files, err := fs.Sub(embedded, "package")
	if err != nil {
		panic(err) // the name is a constant
	}
	serve := http.StripPrefix(Path, http.FileServerFS(files))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path.Ext(r.URL.Path) != ".js" { // no lists of folders
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8") // whatever the system's MIME table says
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "public, max-age=604800")
		serve.ServeHTTP(w, r)
	})
}
