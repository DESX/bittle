package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/desx/bittle/host"
	trak "github.com/desx/trak/go"
)

const (
	pageOut = 1 << 20 // bytes of output one answer holds, unless limit asks for fewer
	maxOut  = 4 << 20 // the most limit may ask for
	follow  = 5 * time.Minute
)

// output answers GET sessions/{n}/programs/{p}/output?offset=O&limit=L with
// at most L bytes of program p's output from O on. Its headers say where
// they start (X-Bittle-Offset), and whether the program runs
// (X-Bittle-Running). An ended program's answer is a range of its file
// (X-Bittle-Size is the file's size). A running one's streams: what the file
// has, then the output as it comes, until the program ends, L bytes went
// out, or a few minutes passed; the client asks again from where it got to.
// If the file can't be read here, a running program's stream starts where
// the host is, and X-Bittle-Offset says so.
func (w *Web) output(rw http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.PathValue("n"))
	p, _ := strconv.Atoi(r.PathValue("p"))
	s := w.h.Session(n)
	offset, limit := bounds(r, pageOut, maxOut)
	fail := func(code int, err error) { answer(rw, code, nil, err) }
	if s == nil || p < 1 {
		fail(http.StatusNotFound, errors.New("no such session or program"))
		return
	}
	c, _, _, _ := w.hub.join("") // first, so the program's end can't slip by
	defer w.hub.leave(c)
	parts := make(chan []byte, 256)
	var over atomic.Bool // the stream fell behind the program
	file, seen, cancel, running := s.Output(p, func(b []byte) {
		select {
		case parts <- append([]byte(nil), b...):
		default:
			over.Store(true)
		}
	})
	defer cancel()
	if !running {
		file = w.file(s, p)
	}
	if file == "" {
		fail(http.StatusNotFound, fmt.Errorf("program %d of session %d has no output file", p, n))
		return
	}
	f, err := w.open(s, p, file)
	if f != nil {
		defer f.Close()
	}
	hd := rw.Header()
	hd.Set("Content-Type", "text/plain; charset=utf-8")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Cache-Control", "no-store")
	if !running {
		if f == nil {
			fail(http.StatusNotFound, fmt.Errorf("the output file can't be read here: %v", err))
			return
		}
		// The size is the record's, not the file's: the program's folder is
		// the model's, and the file may change. The answer is streamed, so
		// a file that shrank meanwhile ends it early, and one that grew adds
		// nothing.
		size, ok := w.ended(s, p)
		if !ok {
			st, _ := f.Stat()
			size = st.Size() // the end is not recorded yet
		}
		offset = min(offset, size)
		hd.Set("X-Bittle-Offset", strconv.FormatInt(offset, 10))
		hd.Set("X-Bittle-Size", strconv.FormatInt(size, 10))
		hd.Set("X-Bittle-Running", "0")
		io.Copy(rw, io.NewSectionReader(f, offset, min(limit, size-offset)))
		return
	}

	if offset < seen && f == nil {
		offset = seen // what came before is only at the far end
	}
	hd.Set("X-Bittle-Offset", strconv.FormatInt(offset, 10))
	hd.Set("X-Bittle-Running", "1")
	rc := http.NewResponseController(rw)
	next, end := offset, offset+limit // the next byte to send, and the bound
	if next < seen {
		k, _ := io.Copy(rw, io.NewSectionReader(f, next, min(seen, end)-next))
		next += k
	}
	pos := seen // where the next live part starts
	deadline := time.NewTimer(follow)
	defer deadline.Stop()
	for next < end && !over.Load() {
		if rc.Flush() != nil {
			return
		}
		select {
		case b := <-parts:
			pos = pass(rw, b, pos, &next, end)
			continue
		case it := <-c.ch:
			if it.e.Session != n || it.e.Kind != fmt.Sprintf("programs.%d.end", p-1) {
				continue
			}
			for len(parts) > 0 { // what came before the end
				pos = pass(rw, <-parts, pos, &next, end)
			}
		case <-c.cut:
		case <-deadline.C:
		case <-r.Context().Done():
		}
		return
	}
}

// open opens program p's output file through Options.Open, unless its
// session is remote: only a regular file, and the one web first opened
// under that name, if it opened one.
func (w *Web) open(s *host.Session, p int, file string) (*os.File, error) {
	if w.o.Remote != nil && w.o.Remote(s) {
		return nil, errors.New("this session's output is at the far end of its run context")
	}
	f, err := w.o.Open(s, file)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	key := [2]int{s.Number(), p}
	w.mu.Lock()
	defer w.mu.Unlock()
	switch first := w.files[key]; {
	case err != nil:
	case !st.Mode().IsRegular():
		err = errors.New("not a regular file")
	case first != nil && !os.SameFile(first, st):
		err = errors.New("not the file the program started with")
	default:
		w.files[key] = st
		return f, nil
	}
	f.Close()
	return nil, err
}

// noted is a program whose output file note is to open.
type noted struct {
	s *host.Session
	p int
}

// queue asks note to open program p's output file, so open knows it: at
// the event that names it, and at its first output (the runner may make
// the file after it named it), so at most twice, whether or not it opened.
// It is called on the hub's event goroutine, so it only queues: a slow
// Options.Open holds note, never the event streams. If the queue is full,
// the file is known at its first request.
func (w *Web) queue(s *host.Session, p int, output bool) {
	key, bit := [2]int{s.Number(), p}, int8(1)
	if output {
		bit = 2
	}
	w.mu.Lock()
	ask := w.files[key] == nil && w.tried[key]&bit == 0
	w.tried[key] |= bit
	w.mu.Unlock()
	if ask {
		select {
		case w.notes <- noted{s, p}:
		default:
		}
	}
}

// noter opens the files queue asks for, one at a time, until Close.
func (w *Web) noter() {
	for {
		select {
		case n := <-w.notes:
			w.note(n.s, n.p)
		case <-w.done:
			return
		}
	}
}

// note opens program p's output file once, unless open knows it already. A
// program that swaps its file before that is not caught; one web did not
// hear of is known at its first request.
func (w *Web) note(s *host.Session, p int) {
	w.mu.Lock()
	_, seen := w.files[[2]int{s.Number(), p}]
	w.mu.Unlock()
	if !seen {
		if f, err := w.open(s, p, w.file(s, p)); err == nil {
			f.Close()
		}
	}
}

// file is the output file the record names for program p.
func (w *Web) file(s *host.Session, p int) string {
	f, _ := w.h.File().Latest().Text(fmt.Sprintf("%s.programs.%d.output", s.Path(), p-1))
	return f
}

// ended is the size of program p's output, as its recorded end says.
func (w *Web) ended(s *host.Session, p int) (int64, bool) {
	l, err := w.h.File().Latest().List(fmt.Sprintf("%s.programs.%d.end", s.Path(), p-1))
	if err != nil || l.Len() == 0 {
		return 0, false
	}
	ends, err := trak.Items[struct{ Bytes int64 }](l, l.Len()-1, l.Len())
	if err != nil || len(ends) != 1 {
		return 0, false
	}
	return ends[0].Bytes, true
}

// pass writes what of part, which starts at pos, lies in [next, end).
func pass(rw io.Writer, part []byte, pos int64, next *int64, end int64) int64 {
	lo, hi := max(*next, pos), min(end, pos+int64(len(part)))
	if lo < hi && lo == *next {
		k, _ := rw.Write(part[lo-pos : hi-pos])
		*next += int64(k)
	}
	return pos + int64(len(part))
}
