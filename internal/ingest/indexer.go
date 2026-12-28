package ingest

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"google.golang.org/protobuf/encoding/protodelim"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

// segment says where to write a segment, and which part of which index it is.
type segment struct {
	file       string
	generation string
	shard      int
	shardCount int
}

// runIndexer writes one segment file by running the indexer on the documents
// that arrive on docs, until docs is closed. After an error it stops receiving,
// so senders must also watch for that.
func runIndexer(ctx context.Context, indexer string, out segment, docs <-chan *trawlv1.Document) error {
	cmd := exec.CommandContext(ctx, indexer, "--out", out.file, "--generation", out.generation,
		"--shard", fmt.Sprintf("%d/%d", out.shard, out.shardCount))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	// A process that the indexer left behind could hold stderr open forever.
	cmd.WaitDelay = 5 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	sendErr := sendDocuments(stdin, docs)
	err = cmd.Wait()

	// If the indexer died, sending failed with a bare "broken pipe". Its exit
	// status and stderr say why.
	if err != nil {
		if message := bytes.TrimSpace(stderr.Bytes()); len(message) > 0 {
			return fmt.Errorf("%s: %w: %s", indexer, err, message)
		}
		return fmt.Errorf("%s: %w", indexer, err)
	}
	if sendErr != nil {
		return fmt.Errorf("%s exited before reading all documents: %w", indexer, sendErr)
	}
	if _, err := os.Stat(out.file); err != nil {
		return fmt.Errorf("%s wrote no segment: %w", indexer, err)
	}
	return nil
}

// sendDocuments writes each document with its size in front, then closes stdin
// to tell the indexer that there are no more.
func sendDocuments(stdin io.WriteCloser, docs <-chan *trawlv1.Document) error {
	defer stdin.Close()
	out := bufio.NewWriterSize(stdin, 1<<16)
	for doc := range docs {
		if _, err := protodelim.MarshalTo(out, doc); err != nil {
			return err
		}
	}
	return out.Flush()
}
