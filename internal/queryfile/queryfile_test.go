package queryfile

import (
	"strings"
	"testing"
)

func TestRead(t *testing.T) {
	got, err := Read(strings.NewReader(`
{"name": "a-1", "group": "a", "pattern": "x", "literal": true, "case_insensitive": true}

{"name": "b-1", "group": "b", "pattern": "y.*"}
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (Query{"a-1", "a", "x", true, true}) || got[1] != (Query{"b-1", "b", "y.*", false, false}) {
		t.Errorf("got %+v", got)
	}
}

func TestReadRejects(t *testing.T) {
	const good = `{"name":"n","group":"g","pattern":"p"}`
	for _, tc := range []struct{ in, want string }{
		{"", "no queries"},
		{good + "\nnonsense", "line 2"},
		{`{"name":"n","group":"g"}`, "pattern"},
		{`{"name":"n","group":"g","pattern":"p","regex":true}`, "regex"},
		{good + good, "more than one"},
	} {
		if _, err := Read(strings.NewReader(tc.in)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got %v, want an error with %q", tc.in, err, tc.want)
		}
	}
}
