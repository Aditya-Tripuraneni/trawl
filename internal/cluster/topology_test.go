package cluster

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseTopology(t *testing.T) {
	got, err := ParseTopology("h1:9001, h2:9001; h1:9002,[::1]:9002")
	if err != nil {
		t.Fatal(err)
	}
	want := Topology{{"h1:9001", "h2:9001"}, {"h1:9002", "[::1]:9002"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestParseTopologyRejects(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", "shard 0"},
		{"empty shard", "h1:1;;h2:2", "shard 1"},
		{"trailing separator", "h1:1;", "shard 1"},
		{"empty replica", "h1:1,,h2:1", "shard 0"},
		{"no port", "h1", "h1"},
		{"no host", ":9001", "host"},
		{"port not a number", "h1:http", "port"},
		{"port too large", "h1:70000", "port"},
		{"port zero", "h1:0", "port"},
		{"same replica twice", "h1:1,h1:1", "more than once"},
		{"replica in two shards", "h1:1;h1:1", "more than once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseTopology(tc.in)
			if err == nil {
				t.Fatalf("accepted as %v", got)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}
