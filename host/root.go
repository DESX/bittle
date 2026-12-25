package host

import (
	"errors"
	"fmt"
	"strings"

	trak "github.com/desx/trak/go"
)

// roots are the names of the root lists the modules declare in Module.Root:
// each line that declares one is "name: list(type)", maybe with a comment.
func roots(modules []Module) map[string]bool {
	out := map[string]bool{}
	for _, m := range modules {
		for _, line := range strings.Split(m.Root, "\n") {
			name, typ, ok := strings.Cut(line, ":")
			if name = strings.TrimSpace(name); ok && name != "" && !strings.HasPrefix(name, "#") &&
				strings.HasPrefix(strings.TrimSpace(typ), "list(") {
				out[name] = true
			}
		}
	}
	return out
}

// Append records items in a list of the root object that a module declared
// through Module.Root, such as settings' settings or connections'
// connections: what belongs to the application and to no session. The items
// go in one record group, which survives a crash whole or not at all, and
// each has its event, of Session 0 and Kind "root." and the list's name,
// once the group is written. version is the last item's.
//
// It may be called from any goroutine. Off the loop it waits for the loop,
// as Start does, and its events are told before it returns. From a hook, on
// the loop, the items go in the record group of the hook's task, and their
// events come in order, after that group is written. After Close it fails.
func (h *Host) Append(list string, items ...any) (version uint64, err error) {
	switch {
	case !h.roots[list]:
		return 0, fmt.Errorf("host: %q is not a root list that a module declared", list)
	case len(items) == 0:
		return 0, errors.New("host: no item to record")
	}
	if h.onLoop() {
		return h.appendRoot(list, items)
	}
	written := false
	cerr := h.call(func() {
		if version, err = h.appendRoot(list, items); err == nil {
			h.after = append(h.after, func() { written = true }) // dropped if the group is not written
		}
	})
	switch {
	case cerr != nil:
		return 0, cerr
	case err != nil:
		return 0, err
	case !written:
		return 0, fmt.Errorf("host: can't record %s: the record could not be written", list)
	}
	return version, nil
}

// appendRoot records items in a root list, in the task's group, and tells
// of each once the group is written. On the loop only.
func (h *Host) appendRoot(list string, items []any) (uint64, error) {
	var out []told
	add := func(g *trak.Group) error {
		out = out[:0]
		for _, v := range items {
			a, err := g.Append(list, v)
			if err != nil {
				return fmt.Errorf("can't record %s: %w", list, err)
			}
			out = append(out, told{e: Event{Kind: "root." + list, Path: a.Path}, v: a.Version})
		}
		return nil
	}
	var err error
	if h.g != nil {
		if err = add(h.g); err != nil && h.gerr == nil {
			h.gerr = err // a group with a part missing is not written at all
		}
	} else {
		// An Events hook, after its group is written, or a task the record
		// refused: the items go in a group of their own.
		err = h.file.Together(add)
	}
	if err != nil {
		return 0, err
	}
	h.pending = append(h.pending, out...)
	return out[len(out)-1].v, nil
}
