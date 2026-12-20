package backend

import (
	"context"
	"errors"
	"strings"
	"sync"

	trak "github.com/desx/trak/go"

	"github.com/desx/bittle/clock"
	"github.com/desx/bittle/internal/store"
)

// Replay is the kind that serves the replies of a recorded session again, in
// order, read back from a trak file.
func Replay() Kind {
	return Kind{
		Name:  "replay",
		Label: "Replay of a recorded session",
		Options: []Field{
			{Name: "session", Label: "Session", Desc: "Such as s12"},
			{Name: "file", Label: "Trak file", Desc: "Empty: this engine's own file", Optional: true},
		},
		New: func(c Conn) (Backend, error) {
			name := c.Options["file"]
			if name == "" {
				name = c.File
			}
			id := strings.TrimPrefix(c.Options["session"], "s")
			if id == "" {
				return nil, errors.New("session is missing")
			}
			return &replayBackend{clock: c.Clock, file: name, path: "sessions." + id, next: map[string]int{}}, nil
		},
	}
}

type replayBackend struct {
	file, path string
	clock      *clock.Clock

	mu      sync.Mutex
	replies []Reply
	loaded  bool
	next    map[string]int // session -> how many replies it has had
}

func (b *replayBackend) SetCredential(*Credential) {}

func (b *replayBackend) load() error {
	if b.loaded {
		return nil
	}
	f, err := trak.Open(b.file)
	if err != nil {
		return err
	}
	defer f.Close()
	turns, err := f.Latest().List(b.path + ".turns")
	if err != nil {
		return err
	}
	b.replies = nil
	err = turns.Range(0, turns.Len(), func(_ uint64, item any) error {
		o, ok := item.(*trak.Object)
		if !ok {
			return nil
		}
		// A turn with several replies was retried; the last one counted.
		if r := store.Last(o, "reply"); r != nil {
			v := store.Values(r)
			b.replies = append(b.replies, Reply{Text: v["text"], Used: store.ParseNum(v["used"]), Limit: store.ParseNum(v["limit"])})
		}
		return nil
	})
	b.loaded = err == nil
	return err
}

func (b *replayBackend) Chat(ctx context.Context, r Request, onText func(string)) (Reply, error) {
	out, err := b.take(r.Meta.Session)
	if err != nil {
		return Reply{}, err
	}
	pace := r.Pace
	if pace == nil {
		pace = func() float64 { return 0 }
	}
	if err := stream(ctx, b.clock, out.Text, pace, onText); err != nil {
		return Reply{}, err
	}
	return out, nil
}

func (b *replayBackend) take(session string) (Reply, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(); err != nil {
		return Reply{}, err
	}
	i := b.next[session]
	if i >= len(b.replies) {
		return Reply{}, errors.New("the recording has no more replies")
	}
	b.next[session] = i + 1
	return b.replies[i], nil
}
