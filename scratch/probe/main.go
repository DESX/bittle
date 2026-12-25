// Command probe makes a newcomer's likely mistakes and prints each error.
package main

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/settings"
	"github.com/desx/bittle/shell"
	"github.com/desx/bittle/web"
)

func main() {
	dir, _ := os.MkdirTemp("", "probe-")
	defer os.RemoveAll(dir)
	n := 0
	file := func() string { n++; return filepath.Join(dir, fmt.Sprint(n, ".trak")) }
	run := shell.Runner(shell.Options{Workdir: dir, Folder: ".bittle/1"})
	good := func(*host.Session) (host.Spec, error) {
		return host.Spec{Model: backend.Replies("bittle done"), Runner: run}, nil
	}
	try := func(what string, o host.Options) {
		func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Printf("%s: PANIC %v\n", what, r)
				}
			}()
			h, err := host.Open(o)
			if err != nil {
				fmt.Printf("%s: Open: %v\n", what, err)
				return
			}
			defer h.Close()
			h.Subscribe(func(e host.Event) {
				if e.Kind == "note" || e.Kind == "state" {
					fmt.Printf("%s: %s %q\n", what, e.Kind, e.Text)
				}
			})
			s, err := h.Start("x")
			if err != nil {
				fmt.Printf("%s: Start: %v\n", what, err)
				return
			}
			s.Send("user", "hi")
			time.Sleep(700 * time.Millisecond)
			fmt.Printf("%s: ends %s %v\n", what, s.State(), s.Err())
		}()
	}
	mod := func(m host.Module) host.Options {
		return host.Options{File: file(), Spec: good, Modules: []host.Module{m}}
	}
	try("no Spec", host.Options{File: file()})
	try("no Model", host.Options{File: file(), Spec: func(*host.Session) (host.Spec, error) { return host.Spec{Runner: run}, nil }})
	try("no Runner", host.Options{File: file(), Spec: func(*host.Session) (host.Spec, error) { return host.Spec{Model: backend.Replies("x")}, nil }})
	try("no folder", host.Options{File: filepath.Join(dir, "no", "x.trak"), Spec: good})
	try("bad workdir", host.Options{File: file(), Spec: func(*host.Session) (host.Spec, error) {
		return host.Spec{Model: backend.Replies("bittle done"), Runner: shell.Runner(shell.Options{Workdir: "/nope", Folder: ".bittle/1"})}, nil
	}})
	try("schema without comma", mod(host.Module{Name: "cards", Session: "cards: [card]"}))
	try("schema unknown type", mod(host.Module{Name: "cards", Session: "cards: [card],"}))
	try("field taken", mod(host.Module{Name: "cards", Session: "  inbox: list(str),\n"}))
	try("command taken", mod(host.Module{Name: "cards", Commands: map[string]func(host.Call) int{"done": func(host.Call) int { fmt.Println("MODULE TOOK done"); return 0 }}}))
	try("two modules, one word", host.Options{File: file(), Spec: good, Modules: []host.Module{messaging.Module(), {Name: "mine", Commands: map[string]func(host.Call) int{"chat": func(host.Call) int { return 0 }}}}})
	try("fake runs out", host.Options{File: file(), Spec: func(*host.Session) (host.Spec, error) {
		return host.Spec{Model: backend.Replies("echo hi"), Runner: run}, nil
	}})
	f := file()
	h, _ := host.Open(host.Options{File: f, Spec: good})
	_, err := host.Open(host.Options{File: f, Spec: good})
	fmt.Println("second process:", err)
	func() {
		defer func() { fmt.Println("web without web.Module: recover", recover()) }()
		w := web.New(h, web.Options{})
		defer w.Close()
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/sessions", strings.NewReader(`{"name":"named"}`))
		r.Header.Set("X-Bittle", "1")
		w.ServeHTTP(rec, r)
		fmt.Println("web without web.Module:", rec.Code, rec.Body)
	}()
	h.Close()
	h, err = host.Open(host.Options{File: f, Spec: good, Modules: []host.Module{messaging.Module()}})
	fmt.Println("add a module to an old file:", err)
	if h != nil {
		h.Close()
	}
	h, err = host.Open(host.Options{File: f, Spec: good})
	fmt.Println("take it away again:", err)
	if h != nil {
		h.Close()
	}
	_, _, err = settings.Open(settings.Options{Settings: settings.BuiltIn("model")}, host.Options{File: file()})
	fmt.Println("settings, no Model func:", err)
	_, _, err = settings.Open(settings.Options{Model: func(string) (host.Model, error) { return nil, nil }, Settings: []settings.Setting{{Name: "tone", Kind: settings.Enum, Choices: []string{"a"}}}}, host.Options{File: file()})
	fmt.Println("enum without default:", err)
	func() {
		defer func() { fmt.Println("BuiltIn typo: recover", recover()) }()
		fmt.Println("BuiltIn typo:", settings.BuiltIn("modle"))
	}()
}
