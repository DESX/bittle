package widgets

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHandler(t *testing.T) {
	other := fstest.MapFS{"client.js": {Data: []byte("export const x = 1;")}, "table.js": {Data: []byte("not this one")}}
	h := Handler(other)
	for path, want := range map[string]string{"/table.js": "customElements", "/client.js": "export const x", "/bittle.css": "--bittle", "/chat.js": "bittle-chat", "/compose.js": "bittle-compose", "/chat.css": ".bittle-chat"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %.40q", path, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/", "/nothing.js", "/../widgets.go"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code == http.StatusOK {
			t.Errorf("%s: served", path)
		}
	}
}
