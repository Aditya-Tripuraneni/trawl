package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

const oneMatch = `{"files":[{"repo":"linux","path":"mm/slab.c","matching_lines":1,"lines":[
	{"number":7,"text":"void *kmalloc(int);","ranges":[{"begin":6,"end":13}]}]}],
	"stats":{"files_matched":1,"lines_matched":1}}`

// trawl runs the command against a server that always gives the same answer.
func trawl(t *testing.T, status int, body string, color bool, args ...string) (exit int, stdout, stderr string, query url.Values) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	var out, errs bytes.Buffer
	exit = run(t.Context(), append([]string{"-server", server.URL}, args...), &out, &errs, color)
	return exit, out.String(), errs.String(), query
}

func TestPrintsMatches(t *testing.T) {
	exit, stdout, stderr, query := trawl(t, 200, oneMatch, false, "-i", "-F", "-repo", "lin", "-file", `\.c$`, "kmalloc")
	if exit != 0 || stderr != "" {
		t.Errorf("exit %d, stderr %q", exit, stderr)
	}
	if want := "linux/mm/slab.c:7:void *kmalloc(int);\n"; stdout != want {
		t.Errorf("got %q, want %q", stdout, want)
	}
	for name, want := range map[string]string{"q": "kmalloc", "i": "1", "literal": "1", "repo": "lin", "file": `\.c$`} {
		if got := query.Get(name); got != want {
			t.Errorf("parameter %s: got %q, want %q", name, got, want)
		}
	}
}

func TestOptionsAfterThePattern(t *testing.T) {
	_, _, stderr, query := trawl(t, 200, oneMatch, false, "-F", "kmalloc", "-i", "--file", "mm/")
	if stderr != "" || query.Get("q") != "kmalloc" || query.Get("i") != "1" || query.Get("literal") != "1" || query.Get("file") != "mm/" {
		t.Errorf("stderr %q, query %v", stderr, query)
	}
	_, _, stderr, query = trawl(t, 200, oneMatch, false, "-F", "--", "-i")
	if stderr != "" || query.Get("q") != "-i" || query.Has("i") {
		t.Errorf("stderr %q, query %v", stderr, query)
	}
}

func TestColor(t *testing.T) {
	_, stdout, _, _ := trawl(t, 200, oneMatch, true, "kmalloc")
	if want := "void *\x1b[1;31mkmalloc\x1b[m(int);\n"; !strings.HasSuffix(stdout, want) {
		t.Errorf("got %q, want it to end in %q", stdout, want)
	}
}

func TestUseColor(t *testing.T) {
	file, err := os.Create(t.TempDir() + "/out")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	device, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()

	env := func(vars ...string) func(string) string {
		return func(name string) string {
			for _, v := range vars {
				if value, ok := strings.CutPrefix(v, name+"="); ok {
					return value
				}
			}
			return ""
		}
	}
	for _, tc := range []struct {
		name string
		out  *os.File
		env  func(string) string
		want bool
	}{
		{"terminal", device, env("TERM=xterm"), true},
		{"file", file, env("TERM=xterm"), false},
		{"NO_COLOR", device, env("TERM=xterm", "NO_COLOR=1"), false},
		{"empty NO_COLOR", device, env("TERM=xterm", "NO_COLOR="), true},
		{"dumb terminal", device, env("TERM=dumb"), false},
	} {
		if got := useColor(tc.out, tc.env); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestExitStatus(t *testing.T) {
	const incomplete = `"incomplete":true,"problems":[{"shard":1,"message":"did not answer in time"}]`
	for _, tc := range []struct {
		name   string
		status int
		body   string
		exit   int
		stderr string
	}{
		{"match", 200, oneMatch, 0, ""},
		{"no match", 200, `{"files":[]}`, 1, ""},
		{"incomplete with matches", 200, strings.Replace(oneMatch, "{", "{"+incomplete+",", 1), 2, "shard 1 did not answer in time"},
		{"incomplete without matches", 200, "{" + incomplete + "}", 2, "incomplete"},
		{"invalid pattern", 400, `{"error":{"code":"invalid_query","message":"missing )"}}`, 2, "missing )"},
		{"not our server", 502, "<html>Bad gateway</html>", 2, "502"},
		{"broken answer", 200, "<html>Welcome</html>", 2, "not valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exit, _, stderr, _ := trawl(t, tc.status, tc.body, false, "x")
			if exit != tc.exit {
				t.Errorf("exit status %d, want %d", exit, tc.exit)
			}
			if !strings.Contains(stderr, tc.stderr) || (tc.stderr == "") != (stderr == "") {
				t.Errorf("stderr %q, want %q", stderr, tc.stderr)
			}
		})
	}
}

func TestSaysWhenLinesAreLeftOut(t *testing.T) {
	body := strings.Replace(oneMatch, `"lines_matched":1`, `"lines_matched":25`, 1)
	if _, _, stderr, _ := trawl(t, 200, body, false, "x"); !strings.Contains(stderr, "1 of 25") {
		t.Errorf("stderr %q does not say that 1 of 25 lines was printed", stderr)
	}
}

func TestSaysWhenTheAnswerIsAtItsSizeLimit(t *testing.T) {
	body := `{"files":[{"repo":"r","path":"a.c","matching_lines":1,"lines":[{"number":1,"text":"x","ranges":[]}]},
		{"repo":"r","path":"b.c","matching_lines":24,"lines":[]}],"stats":{"files_matched":2,"lines_matched":25}`
	_, _, stderr, _ := trawl(t, 200, body+"}", false, "x")
	if !strings.Contains(stderr, "1 of 25") || !strings.Contains(stderr, "size limit") || strings.Contains(stderr, "-max-files") {
		t.Errorf("stderr %q does not say that the answer reached its size limit", stderr)
	}
	// Files also come without lines when the time was over, which it says already.
	_, _, stderr, _ = trawl(t, 200, body+`,"incomplete":true,"problems":[{"shard":1,"message":"was slow"}]}`, false, "x")
	if strings.Contains(stderr, "size limit") {
		t.Errorf("stderr %q blames the size of an incomplete answer", stderr)
	}
}

func TestJSON(t *testing.T) {
	exit, stdout, _, _ := trawl(t, 200, oneMatch, true, "-json", "x")
	if exit != 0 || stdout != oneMatch {
		t.Errorf("exit %d, output %q; want the server's answer unchanged", exit, stdout)
	}
}

func TestBadUsage(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "no pattern"},
		{[]string{"foo", "--", "-i"}, "more than one pattern"},
		{[]string{"foo", "bar"}, "more than one pattern"},
		{[]string{"-max-files", "0", "foo"}, "-max-files"},
		{[]string{"-max-lines", "1001", "foo"}, "between 1 and 1000"},
		{[]string{"-timeout", "0s", "foo"}, "-timeout"},
		{[]string{"-nonsense", "foo"}, "nonsense"},
		{[]string{"-server", "localhost:8080", "foo"}, "http://host:port"},
	} {
		var out, errs bytes.Buffer
		if exit := run(t.Context(), tc.args, &out, &errs, false); exit != 2 {
			t.Errorf("%q: exit status %d, want 2", tc.args, exit)
		}
		if !strings.Contains(errs.String(), tc.want) {
			t.Errorf("%q: stderr %q does not mention %q", tc.args, errs.String(), tc.want)
		}
		// All of the help would hide it.
		if n := strings.Count(errs.String(), "\n"); n > 2 {
			t.Errorf("%q: %d lines for an error", tc.args, n)
		}
	}
}

func TestHelp(t *testing.T) {
	var out, errs bytes.Buffer
	if exit := run(t.Context(), []string{"-h"}, &out, &errs, false); exit != 0 || !strings.Contains(out.String(), "-max-files") || errs.Len() != 0 {
		t.Errorf("exit %d, output %q, stderr %q", exit, out.String(), errs.String())
	}
}

// The server cuts very long lines, and the match can be in the part that is gone.
func TestMatchBeyondTheCutIsMentioned(t *testing.T) {
	body := `{"files":[{"repo":"r","path":"p","lines":[{"number":1,"text":"ab","truncated":true,"ranges":[]}]}],"stats":{"lines_matched":1}}`
	if _, stdout, _, _ := trawl(t, 200, body, false, "x"); stdout != "r/p:1:ab... [match is further right]\n" {
		t.Errorf("got %q", stdout)
	}
}

func TestVisible(t *testing.T) {
	for in, want := range map[string]string{
		"plain\ttext é 漢 \uFFFD": "plain\ttext é 漢 \uFFFD",
		"\x1b]0;title\x07":       `\x1b]0;title\x07`,
		"a\nb\rc\x00\x7f":        `a\x0ab\x0dc\x00\x7f`,
		"\u009b31m":              `\u009b31m`,
		"if \u202e\u2066admin":   `if \u202e\u2066admin`,
	} {
		if got := visible(in); got != want {
			t.Errorf("visible(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPrintedTextCannotControlTheTerminal(t *testing.T) {
	const esc = `\u001b[2J` // as JSON
	body := `{"files":[{"repo":"r` + esc + `","path":"p\n` + esc + `","lines":[
		{"number":1,"text":"` + esc + `match` + esc + `\r","ranges":[{"begin":2,"end":12}]}]}],
		"stats":{"lines_matched":1}}`
	_, stdout, _, _ := trawl(t, 200, body, false, "x")
	if want := `r\x1b[2J/p\x0a\x1b[2J:1:\x1b[2Jmatch\x1b[2J` + "\n"; stdout != want {
		t.Errorf("got %q, want %q", stdout, want)
	}

	_, _, stderr, _ := trawl(t, 400, `{"error":{"message":"`+esc+`"}}`, false, "x")
	if strings.Contains(stderr, "\x1b") {
		t.Errorf("an error message reached the terminal unfiltered: %q", stderr)
	}
}

func TestMatchCoveringALineEnding(t *testing.T) {
	body := `{"files":[{"repo":"r","path":"p","lines":[{"number":1,"text":"ab\r","ranges":[{"begin":1,"end":3}]}]}],"stats":{"lines_matched":1}}`
	if _, stdout, _, _ := trawl(t, 200, body, false, "x"); stdout != "r/p:1:ab\n" {
		t.Errorf("got %q, want it to end after the match", stdout)
	}
}
