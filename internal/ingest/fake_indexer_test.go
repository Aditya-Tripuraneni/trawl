package ingest

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protodelim"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

// The test binary stands in for trawl-index when this variable is set, and
// behaves as its value says.
const fakeIndexerEnv = "TRAWL_FAKE_INDEXER"

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeIndexerEnv); mode != "" {
		if err := fakeIndexer(mode); err != nil {
			fmt.Fprintln(os.Stderr, "fake indexer:", err)
			os.Exit(3)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeIndexer(mode string) error {
	flags := flag.NewFlagSet("fake indexer", flag.ContinueOnError)
	file := flags.String("out", "", "")
	generation := flags.String("generation", "", "")
	shard := flags.String("shard", "", "")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return err
	}
	var number, count int
	if _, err := fmt.Sscanf(*shard, "%d/%d", &number, &count); err != nil {
		return fmt.Errorf("bad shard %q: %w", *shard, err)
	}
	if *generation == "" || number >= count || filepath.Base(*file) != shardFile(number) {
		return fmt.Errorf("unexpected arguments %q", os.Args[1:])
	}
	out := *file
	switch mode {
	case "ok":
		return writeFakeSegment(out)
	case "fail at once":
		return errors.New("no space left on device")
	case "fail at end":
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			return err
		}
		return errors.New("no space left on device")
	case "exit 0 without reading":
		return nil
	case "exit 0 without writing":
		_, err := io.Copy(io.Discard, os.Stdin)
		return err
	case "hang":
		if err := os.WriteFile(out+".started", nil, 0o644); err != nil {
			return err
		}
		time.Sleep(time.Minute)
		return errors.New("was not stopped")
	}
	return fmt.Errorf("unknown mode %q", mode)
}

// fakeDoc is one line of a fake segment. The fields are bytes so that JSON
// keeps them exactly.
type fakeDoc struct {
	Repo, Path, Content []byte
}

func writeFakeSegment(file string) error {
	out, err := os.Create(file + ".tmp")
	if err != nil {
		return err
	}
	in, lines := bufio.NewReader(os.Stdin), json.NewEncoder(out)
	for {
		var doc trawlv1.Document
		err := protodelim.UnmarshalOptions{MaxSize: -1}.UnmarshalFrom(in, &doc)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if err := lines.Encode(fakeDoc{[]byte(doc.Repo), doc.Path, doc.Content}); err != nil {
			return err
		}
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(out.Name(), file)
}

// useFakeIndexer makes the indexer that it returns behave as mode says, until
// the end of the test or the next call.
func useFakeIndexer(t *testing.T, mode string) string {
	t.Helper()
	t.Setenv(fakeIndexerEnv, mode)
	// Under the race detector every process otherwise sleeps for a second
	// before it exits.
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return self
}

func readFakeSegment(t *testing.T, file string) []fakeDoc {
	t.Helper()
	in, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	var docs []fakeDoc
	for lines := json.NewDecoder(in); ; {
		var doc fakeDoc
		if err := lines.Decode(&doc); err == io.EOF {
			return docs
		} else if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, doc)
	}
}
