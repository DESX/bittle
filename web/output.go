package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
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
	offset, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	limit, err := strconv.ParseInt(r.URL.Query().Get("limit"), 10, 64)
	if err != nil || limit <= 0 {
		limit = pageOut
	}
	limit, offset = min(limit, maxOut), max(offset, 0)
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
		file, _ = w.h.File().Latest().Text(fmt.Sprintf("%s.programs.%d.output", s.Path(), p-1))
	}
	if file == "" {
		fail(http.StatusNotFound, fmt.Errorf("program %d of session %d has no output file", p, n))
		return
	}
	f, err := w.o.Open(s, file)
	if err == nil {
		defer f.Close()
		if st, serr := f.Stat(); serr != nil || !st.Mode().IsRegular() {
			f, err = nil, errors.New("not a regular file")
		}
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
