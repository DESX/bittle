//go:build unix

package messaging

import (
	"bytes"
	"context"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Bash is the oracle for the parser: what parse accepts, bash must read the
// same way. The harness's bittle tells what it was called with, and a and b
// tell that they ran; any other command is not found.
const harness = `bittle() { if [ "$1" = start ]; then shift 2; printf 'START:%s\036' "$*" >&3; else printf 'CALL:%s\036' "$1" >&3; fi; }
a() { printf 'RAN:a\036' >&3; }
b() { printf 'RAN:b\036' >&3; }
`

// bash runs src in a fresh folder: what the harness said, whether bash -n
// took it, and the files the run left besides the script.
func bash(t testing.TB, src string) (said string, syntax bool, files int) {
	dir := t.TempDir()
	script := filepath.Join(dir, "s.sh")
	if err := os.WriteFile(script, []byte(harness+src+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	env := []string{"PATH=" + dir, "HOME=" + dir} // only builtins and the harness run
	sh, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	n := exec.CommandContext(ctx, sh, "-n", script)
	n.Env = env
	if n.Run() != nil {
		return "", false, 0
	}
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, sh, "-c", `exec 3>&1 1>/dev/null 2>/dev/null </dev/null; . "$0"`, script)
	cmd.Dir, cmd.Env, cmd.Stdout = dir, env, &out
	cmd.Run()
	ls, _ := os.ReadDir(dir)
	return out.String(), true, len(ls) - 1
}

// against checks one reply: a done-only reply runs nothing but its call and
// writes nothing; a start call's message is bash's, where it has nothing
// for bash to expand; neither is something bash can't read.
func against(t testing.TB, reply string) {
	st, problem := parse(reply, "bittle")
	if problem != "" {
		return // a refusal costs a turn, but runs nothing wrong
	}
	said, syntax, files := bash(t, reply)
	if !syntax {
		if st.only {
			t.Errorf("%q: done-only, but bash can't read it", reply)
			return
		}
		c := command(reply)
		first := strings.TrimSuffix(reply, c.rest)
		if c.sep != 0 {
			first = first[:len(first)-1]
		}
		if _, ok, _ := bash(t, first); !ok {
			t.Errorf("%q: bash can't read the start call %q", reply, first)
		}
		return // a mistake later in the program: the model's
	}
	calls := strings.Split(strings.TrimSuffix(said, "\036"), "\036")
	if st.only {
		if len(calls) != 1 || !strings.HasPrefix(calls[0], "CALL:") || files != 0 {
			t.Errorf("%q: done-only, but bash ran %q and left %d files", reply, said, files)
		}
		return
	}
	c := command(reply)
	msg, ok := strings.CutPrefix(calls[0], "START:")
	if c.sep == '&' || c.sep == '|' { // in the background or a pipe: it may come later
		for _, call := range calls {
			if m, found := strings.CutPrefix(call, "START:"); found {
				msg, ok = m, true
			}
		}
	}
	if !ok {
		t.Errorf("%q: bash did not run the start call first: %q", reply, said)
		return
	}
	if strings.ContainsAny(reply, "$`*?[~{") {
		return // expansions stay as written in the message
	}
	if got := strings.TrimSpace(clean(msg)); got != st.text {
		t.Errorf("%q: the message is %q, bash's %q", reply, st.text, got)
	}
}

var alphabet = []string{" ", "a", "b", "x", "'", "\"", "\\", "$", "$'", "`", "$(", "(", ")", ";", "&", "|", "#",
	"\n", "<", ">", "<<", "<<'E'", "<<E", "\nE\n", "E", "-", "{", "}", "*", "\t", "\\n", "\\x41", "~", "=", "&&", "2>",
	// Substitutions, arithmetic and case, which the reader stops at.
	"$((", "))", "$[", "]", "${", "case ", " in ", "esac", ";;", "\\\n", "\"$(", "`a`", "$\\\n("}

// A seeded run of random replies against bash. (A hostile review's probe,
// with done-only replies too.)
func TestAgainstBash(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	rng := rand.New(rand.NewSource(1))
	n := 3000
	if testing.Short() {
		n = 200
	}
	for i := 0; i < n && !t.Failed(); i++ {
		var b strings.Builder
		b.WriteString([]string{"bittle start 1 ", "bittle start 2 x", "bittle done ", "bittle blocked x "}[rng.Intn(4)])
		for k := rng.Intn(10) + 1; k > 0; k-- {
			b.WriteString(alphabet[rng.Intn(len(alphabet))])
		}
		against(t, b.String())
	}
}

// FuzzParse is the same against any input: go test -fuzz=FuzzParse
// ./messaging/. It runs bash on what the fuzzer makes, in a fresh folder
// without PATH, so it leaves out what could reach out of that folder or
// the test: paths, other folders, and builtins that run text or end
// processes.
func FuzzParse(f *testing.F) {
	if _, err := exec.LookPath("bash"); err != nil {
		f.Skip("no bash")
	}
	for _, seed := range []string{
		"bittle done - <<EOF; a\nresult\nEOF", "bittle done x <<EOF ; b\nEOF", "bittle done \"$(a)\"",
		"bittle start 1 \"msg\" >x; a", "bittle start 1 msg)", "bittle start 1 $'\\x41BC'", "bittle start 1 'x'\\\n; a",
		"bittle done - <<'E O'\nE O\n", "bittle done <<EOF\nEOF\na", "bittle done x <<EOF <<FOO\nEOF\na\nFOO",
		"bittle start 1 $(echo x \")\")", "bittle start 1 x\r\na", "bittle start 1 \"x\" &&a", "bittle start 1 x > >(a)",
		"bittle start 1 x <(a)", "bittle start 1 $'it\\'s'", "bittle\tstart 1 x", "\\bittle start 1 x", "bittle st\\\nart 1 x",
		"bittle start 1 $(case x in x) a;; esac) > f", "bittle start 1 \"$(echo \"$(a)\")\"; b", "bittle start 1 $((1+(2))) x",
		"bittle start 1 `a` x", "bittle start 1 $[1+2]", "bittle done \"$\\\n(a)\"", "bittle done - <<E\nx\\\nE\n# $(a)",
		"bittle start 1 $(echo x # )\n) ; a", "bittle done - <<E\n${x:?}\nE", "bittle start 1 \\\r\n0", "bittle done 1027<<'E O'\nE O",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, reply string) {
		if strings.ContainsAny(reply, "/.~%\x00\x1e") || len(reply) > 200 {
			return
		}
		for _, word := range []string{"$'", "cd", "eval", "exec", "kill", "source", "printf", "bash", "trap", "builtin",
			"command", "enable", "ulimit", "PWD", "OLDPWD", "HOME", "pushd", "popd", "read", "mapfile", "fc", "history", "suspend", "exit", "logout"} {
			if strings.Contains(reply, word) {
				return
			}
		}
		against(t, reply)
	})
}
