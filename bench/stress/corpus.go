package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"google.golang.org/protobuf/encoding/protodelim"

	trawlv1 "github.com/Aditya-Tripuraneni/trawl/gen/trawl/v1"
)

const repoName = "stress"

// document is one generated source file. Its shard depends only on its number,
// so it stays there from one generation to the next, as with trawl-ingest.
type document struct {
	path    string
	content string
	shard   int
}

// generation is one build of the index. Unlike trawl-ingest, this program
// decides itself which file goes into which shard. That is what lets it work
// out the right answer of every single shard, and so judge answers in which a
// shard is missing or already has the next generation.
type generation struct {
	name string // also the name of its directory, which is how a shard knows it
	docs []document
}

// makeGenerations returns two generations that differ in every shard: the
// second lacks some files of the first, changes some, and has some new ones.
func makeGenerations(files, shards int) [2]generation {
	random := rand.New(rand.NewPCG(1, 2)) // the same corpus every time
	old := generation{name: "generation-a"}
	for i := range files {
		old.docs = append(old.docs, document{
			path:    fmt.Sprintf("drivers/dir%d/file%d.c", i%97, i),
			content: sourceFile(random, i),
			shard:   i % shards,
		})
	}
	next := generation{name: "generation-b"}
	for i, doc := range old.docs {
		// Dividing first makes these choices independent of the shard.
		switch i / shards % 5 {
		case 0:
			continue
		case 1:
			doc.content += "\nint added; /* TODO: spin_lock(&dev->lock); 12 */\n\treturn kmalloc(1);\n}\n"
		}
		next.docs = append(next.docs, doc)
	}
	for i := files; i < files+files/10+shards; i++ {
		next.docs = append(next.docs, document{
			path:    fmt.Sprintf("drivers/new/file%d.c", i),
			content: sourceFile(random, i),
			shard:   i % shards,
		})
	}
	return [2]generation{old, next}
}

// sourceFile returns something that looks a little like C.
func sourceFile(random *rand.Rand, number int) string {
	pick := func(words ...string) string { return words[random.IntN(len(words))] }
	var b strings.Builder
	fmt.Fprintf(&b, "/* File %d. %s */\n", number, pick("", "TODO: tidy up", "todo", "Größe in bytes", "GRÖßE", "caf\xe9"))
	fmt.Fprintf(&b, "#include <linux/%s.h>\n\n", pick("slab", "mutex", "spinlock"))
	for range 1 + random.IntN(40) {
		name := pick("usb", "net", "disk", "gpu") + "_" + pick("open", "probe", "read", "write")
		fmt.Fprintf(&b, "static %s %s(struct device *dev)\n{\n", pick("int", "void", "long"), name)
		for range random.IntN(12) {
			b.WriteString("\t")
			b.WriteString(pick("spin_lock(&dev->lock);", "mutex_unlock(&dev->mutex);", "kfree(dev->data);", "if (!dev)",
				"dev->data = kmalloc("+strconv.Itoa(random.IntN(4096))+", GFP_KERNEL);", "/* nothing to do here */", ""))
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "\treturn %d;\n}\n", random.IntN(30))
	}
	fmt.Fprintf(&b, "int needle_in_file_%d;", number)
	if random.IntN(4) > 0 {
		b.WriteString("\n") // the others end without a newline
	}
	return b.String()
}

// index is a directory with both generations. Shards open their segment through
// the symlink "current", as they do in production.
type index struct {
	dir string
}

func (x index) current() string { return filepath.Join(x.dir, "current") }

// previous returns the segment that a shard has to go on serving.
func (x index) previous(shard int) string {
	return filepath.Join(x.dir, "previous", fmt.Sprintf("shard-%03d.seg", shard))
}

// use makes a generation the current one, and the one until now the previous one.
// Like trawl-ingest it replaces each symlink in one step, and "previous" first,
// so that a shard starting just now never misses the one until now.
func (x index) use(g generation) error {
	if before, err := os.Readlink(x.current()); err == nil {
		if err := x.link("previous", before); err != nil {
			return err
		}
	}
	return x.link("current", g.name)
}

func (x index) link(name, target string) error {
	next := filepath.Join(x.dir, name+".next")
	if err := os.Symlink(target, next); err != nil {
		return err
	}
	return os.Rename(next, filepath.Join(x.dir, name))
}

func buildIndex(ctx context.Context, bin, dir string, shards int, generations [2]generation) (index, error) {
	x := index{dir: dir}
	for _, g := range generations {
		if err := buildGeneration(ctx, filepath.Join(bin, "trawl-index"), filepath.Join(dir, g.name), shards, g); err != nil {
			return x, fmt.Errorf("build %s: %w", g.name, err)
		}
	}
	return x, x.use(generations[0])
}

func buildGeneration(ctx context.Context, indexer, dir string, shards int, g generation) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	type shardEntry struct {
		File string `json:"file"`
	}
	var manifest struct {
		Generation string       `json:"generation"`
		Shards     []shardEntry `json:"shards"`
	}
	manifest.Generation = g.name
	for shard := range shards {
		file := fmt.Sprintf("shard-%03d.seg", shard)
		manifest.Shards = append(manifest.Shards, shardEntry{file})
		cmd := exec.CommandContext(ctx, indexer, "--out", filepath.Join(dir, file),
			"--generation", g.name, "--shard", fmt.Sprintf("%d/%d", shard, shards))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // Ctrl-C is for this program to handle
		cmd.Stderr = os.Stderr
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		writeErr := writeDocuments(stdin, g, shard)
		if err := cmd.Wait(); err != nil {
			return fmt.Errorf("trawl-index: %w", err)
		}
		if writeErr != nil {
			return writeErr
		}
	}
	content, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "manifest.json"), content, 0o644)
}

func writeDocuments(to io.WriteCloser, g generation, shard int) error {
	defer to.Close()
	out := bufio.NewWriterSize(to, 1<<20)
	for _, doc := range g.docs {
		if doc.shard != shard {
			continue
		}
		message := &trawlv1.Document{Repo: repoName, Path: []byte(doc.path), Content: []byte(doc.content)}
		if _, err := protodelim.MarshalTo(out, message); err != nil {
			return err
		}
	}
	return out.Flush()
}
