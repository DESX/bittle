//go:build unix

package kernel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// adapter asks a model. It calls part for every piece that arrives, which may
// be empty, and returns when ctx ends. Any error means there is no reply.
type adapter interface {
	chat(ctx context.Context, kind int, messages []message, part func(string)) (text string, tokens int, err error)
}

// completions speaks the OpenAI-compatible chat completions API, streamed. The
// key is optional, as is a limit on the tokens of a reply.
type completions struct {
	url, key, model string
	most            int
	effort          string // of reasoning, if the model has that
}

func (o completions) chat(ctx context.Context, _ int, messages []message, part func(string)) (string, int, error) {
	ask := map[string]any{"model": o.model, "messages": messages, "stream": true, "stream_options": map[string]bool{"include_usage": true}}
	if o.most > 0 {
		ask["max_tokens"] = o.most
	}
	if o.effort != "" {
		ask["reasoning_effort"] = o.effort
	}
	body, err := json.Marshal(ask)
	if err != nil {
		return "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", o.url+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", 0, err
	}
	if o.key != "" {
		req.Header.Set("Authorization", "Bearer "+o.key)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		return "", 0, fmt.Errorf("%s: %s", res.Status, strings.TrimSpace(string(b)))
	}
	var text strings.Builder
	tokens, finish := 0, ""
	lines := bufio.NewReader(res.Body)
	for {
		line, err := lines.ReadString('\n')
		data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:")
		if data = strings.TrimSpace(data); ok && data == "[DONE]" {
			break
		} else if ok {
			var chunk struct {
				Choices []struct {
					Delta  struct{ Content string }
					Finish string `json:"finish_reason"`
				}
				Usage struct {
					Total int `json:"total_tokens"`
				}
				Error *struct{ Message string }
			}
			if err := json.Unmarshal([]byte(data), &chunk); err != nil {
				return "", 0, fmt.Errorf("unreadable piece of the stream: %w", err)
			}
			if chunk.Error != nil {
				return "", 0, errors.New(chunk.Error.Message)
			}
			tokens = max(tokens, chunk.Usage.Total)
			piece := ""
			if len(chunk.Choices) > 0 {
				piece = chunk.Choices[0].Delta.Content
				if f := chunk.Choices[0].Finish; f != "" {
					finish = f
				}
			}
			text.WriteString(piece)
			part(piece)
		}
		if err != nil {
			return "", 0, fmt.Errorf("the stream broke off: %w", err)
		}
	}
	if finish != "" && finish != "stop" {
		// Half a program can be valid bash, so it must not run.
		return "", 0, fmt.Errorf("the reply is not complete: %s", finish)
	}
	return text.String(), tokens, nil
}

const fakeHelp = `The fake model (-fake) answers from the user's lines:
  <bash>...</bash>    a reply; several are used one after the other
  <watch>...</watch>  a reply for a watchdog turn
  both take: delay=SECONDS before it, fail=N failures first, tokens=N context size reported
Without one it echoes the line and stops; in a watchdog turn it lets the program go on.`

type fakeReply struct {
	kind                int
	text                string
	delay, fail, tokens int
}

type fake struct {
	h       *harness
	replies []fakeReply
	heard   []string // lines to echo
	before  int      // length of the last conversation
	lines   int      // user lines of its last message that were read
}

var fakeTag = regexp.MustCompile(`<(bash|watch)([^>]*)>(.*?)</(?:bash|watch)>`)
var fakeOption = regexp.MustCompile(`(\w+)=(\d+)`)

// read takes in the user's lines that are new. The last message grows until
// it is answered; a longer conversation means that it was.
func (f *fake) read(messages []message) {
	var lines []string
	for _, l := range strings.Split(messages[len(messages)-1].Content, "\n") {
		if l, ok := strings.CutPrefix(l, "user: "); ok {
			lines = append(lines, l)
		}
	}
	if len(messages) > f.before {
		f.lines = 0
	}
	for _, l := range lines[min(f.lines, len(lines)):] {
		found := fakeTag.FindAllStringSubmatch(l, -1)
		if found == nil {
			f.heard = append(f.heard, l)
		}
		for _, m := range found {
			r := fakeReply{kind: OPERATIONAL, text: m[3]}
			if m[1] == "watch" {
				r.kind = WATCHDOG
			}
			for _, o := range fakeOption.FindAllStringSubmatch(m[2], -1) {
				n, _ := strconv.Atoi(o[2])
				switch o[1] {
				case "delay":
					r.delay = n
				case "fail":
					r.fail = n
				case "tokens":
					r.tokens = n
				}
			}
			f.replies = append(f.replies, r)
		}
	}
	f.before, f.lines = len(messages), len(lines)
}

func (f *fake) chat(ctx context.Context, kind int, messages []message, part func(string)) (string, int, error) {
	f.read(messages)
	end := "bittle-done"
	if kind == WATCHDOG {
		end = "bittle-ok"
	}
	r := fakeReply{text: end}
	at := -1
	for i := range f.replies {
		if f.replies[i].kind == kind {
			at = i
			break
		}
	}
	switch {
	case at >= 0:
		if f.replies[at].fail > 0 {
			f.replies[at].fail--
			return "", 0, errors.New("the fake model was told to fail")
		}
		r = f.replies[at]
		f.replies = append(f.replies[:at:at], f.replies[at+1:]...)
	case kind == COMPACTION:
		r.text = fmt.Sprintf("Notes of the fake model on %d messages.", len(messages))
	case len(f.heard) > 0:
		r.text = "cat <<'END'\nfake: " + strings.Join(f.heard, "\nfake: ") + "\nEND\n" + end
		f.heard = nil
	}
	if r.delay > 0 {
		select {
		case <-ctx.Done():
			return "", 0, ctx.Err()
		case <-time.After(f.h.real(r.delay)):
		}
	}
	for rest := r.text; rest != ""; {
		n := min(16, len(rest))
		part(rest[:n])
		rest = rest[n:]
	}
	return r.text, max(r.tokens, 1), ctx.Err()
}
