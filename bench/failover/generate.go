package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Aditya-Tripuraneni/trawl/bench/internal/harness"
)

const generatedFiles = 600

// generate makes a small git repository, indexes it, and works out the right
// totals for a few queries by looking at every line of every file.
func generate(ctx context.Context, bin, work string, shards int) (index string, queries []harness.Query, truth []totals, err error) {
	files := sourceTree(rand.New(rand.NewPCG(1, 2)))
	repo := filepath.Join(work, "repo")
	for path, content := range files {
		path = filepath.Join(repo, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return "", nil, nil, err
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return "", nil, nil, err
		}
	}
	for _, args := range [][]string{
		{"init", "--quiet"},
		{"add", "--all"},
		{"commit", "--quiet", "--message", "Generated"},
	} {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
		// The user's settings, such as signing or hooks, must not interfere.
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost")
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", nil, nil, fmt.Errorf("git %s: %w\n%s", args[0], err, out)
		}
	}
	out := filepath.Join(work, "index")
	ingest := exec.CommandContext(ctx, filepath.Join(bin, "trawl-ingest"),
		"--repo", "generated="+repo, "--shards", strconv.Itoa(shards), "--out", out)
	if log, err := ingest.CombinedOutput(); err != nil {
		return "", nil, nil, fmt.Errorf("trawl-ingest: %w\n%s", err, log)
	}

	queries = generatedQueries()
	for _, q := range queries {
		t, err := scan(files, q)
		if err != nil {
			return "", nil, nil, err
		}
		truth = append(truth, t)
	}
	return filepath.Join(out, "current"), queries, truth, nil
}

func generatedQueries() []harness.Query {
	return []harness.Query{
		{Name: "literal", Pattern: "spin_lock(", Literal: true},
		{Name: "in every file", Pattern: "return", Literal: true},
		{Name: "in one file", Pattern: "needle_in_file_321", Literal: true},
		{Name: "nowhere", Pattern: "not_in_any_file", Literal: true},
		{Name: "regex", Pattern: `static int [a-z_]+_probe\(`},
		{Name: "alternation", Pattern: "kmalloc|kfree|mutex_unlock"},
		{Name: "any case", Pattern: "TODO", CaseInsensitive: true},
		{Name: "anchored", Pattern: `^\}$`},
		{Name: "no trigram", Pattern: `[0-9][0-9]`},
		{Name: "beyond ASCII", Pattern: "größe", CaseInsensitive: true},
	}
}

// sourceTree returns files that look a little like C, by path.
func sourceTree(random *rand.Rand) map[string]string {
	pick := func(words ...string) string { return words[random.IntN(len(words))] }
	files := map[string]string{"empty": "", "newlines": "\n\n\n", "no_newline_at_end": "return"}
	for i := range generatedFiles {
		var b strings.Builder
		fmt.Fprintf(&b, "/* File %d. %s */\n", i, pick("", "TODO: tidy up", "todo", "Größe in bytes", "GRÖßE"))
		fmt.Fprintf(&b, "#include <linux/%s.h>\n\n", pick("slab", "mutex", "spinlock"))
		for range 1 + random.IntN(12) {
			name := pick("usb", "net", "disk") + "_" + pick("open", "probe", "read")
			fmt.Fprintf(&b, "static %s %s(struct device *dev)\n{\n", pick("int", "void", "long"), name)
			for range random.IntN(8) {
				fmt.Fprintf(&b, "\t%s\n", pick("spin_lock(&dev->lock);", "mutex_unlock(&dev->mutex);", "kfree(dev->data);",
					"dev->data = kmalloc("+strconv.Itoa(random.IntN(4096))+", GFP_KERNEL);", "", "if (!dev)"))
			}
			fmt.Fprintf(&b, "\treturn %d;\n}\n", random.IntN(30))
		}
		fmt.Fprintf(&b, "int needle_in_file_%d;", i)
		if random.IntN(4) > 0 {
			b.WriteString("\n")
		}
		files[fmt.Sprintf("drivers/dir%d/file%d.c", i%17, i)] = b.String()
	}
	return files
}

// scan counts the matching lines the slow and obvious way.
func scan(files map[string]string, q harness.Query) (totals, error) {
	re, err := q.Regexp()
	if err != nil {
		return totals{}, err
	}
	var t totals
	for _, content := range files {
		matching := uint64(0)
		for line := range strings.Lines(content) {
			if re.MatchString(strings.TrimSuffix(line, "\n")) {
				matching++
			}
		}
		if matching > 0 {
			t.Files++
			t.Lines += matching
		}
	}
	return t, nil
}
