# Trawl

Search a whole codebase with a regular expression, and get every match in milliseconds. For your terminal, for coding agents, and as a server for many
repositories.

```console
$ trawl 'func \w+Client\('
cmd/trawl-load/main.go:128:func newSearchClient(opts *options) (*searchClient, error) {
internal/api/client.go:21:func NewClient(address string, h *http.Client) (*Client, error) {
internal/local/project.go:251:func newHTTPClient(dir string) *http.Client {
```

- **Nothing to set up.** Go to a git project and search. The first search builds an index, and later ones use it.
- **Every match.** Trawl finds exactly the lines that a full scan of the same files would, and gives exact totals. If a search could not finish, it
  says so. Binary files, very large files and changes that are not committed are [not searched](docs/getting-started.md#what-is-searched).
- **Made for agents, too.** One command connects Claude Code, Codex and Cursor. Your code stays on your machine.
- **Fast in large projects.** The test was to search a large codebase, the source code of the Linux kernel with its 96,000 files. A typical search
  takes the index 2.3 ms. A tool without an index has to read every file, which takes ripgrep 0.8 s. [All results](docs/results.md), also where others
  are faster.

## Install

On macOS or Linux, with [Homebrew](https://brew.sh):

```sh
brew install aditya-tripuraneni/tap/trawl
```

Or download an archive, or build it yourself: see [Getting started](docs/getting-started.md#install).

## Search

```sh
cd my-project
trawl 'TODO|FIXME'              # a regular expression
trawl -F 'a.b(c)'               # plain text
trawl -i -file '\.go$' timeout  # ignore case, only in Go files
```

Trawl searches the last commit. It names files that you have changed or added since then. [Getting started](docs/getting-started.md) has the rest.

## Connect your coding agent

```sh
trawl -setup
```

This finds the agents that you have, shows what it would change, and asks before it does. The agent then has a tool that finds every match in the
project with one call. [Coding agents](docs/agents.md) says more, also about agents that it does not know.

## One project, or all of a company's code

For one project, everything runs on your computer. There is no cluster, and nothing to operate.

The same engine can also run on several machines, for a search over all repositories that a company has. That can be more than one machine can hold or
search quickly, so each one searches a part, and a server puts the answers together. With copies of each part, the search goes on when a machine fails.
[Running a cluster](docs/cluster.md) shows how.

## When to use something else

- In a small project, [ripgrep](https://github.com/BurntSushi/ripgrep) is as good, and needs no index.
- To search changes that are not committed yet, use ripgrep or `git grep`. Trawl only says which files have some.
- To find code by what it means rather than by its text, you need a different kind of tool.

## Documentation

| Page | What it is for |
|---|---|
| [Getting started](docs/getting-started.md) | Installing, searching, options, where the index is |
| [Coding agents](docs/agents.md) | Connecting an agent, and what it gets |
| [Running a cluster](docs/cluster.md) | Serving many repositories to many people, with Docker or Kubernetes |
| [When something goes wrong](docs/problems.md) | Messages and what to do about them |
| [Measured results](docs/results.md) | Speed next to ripgrep and Zoekt, slow and failing servers |
| [How it works](docs/design.md) | The design, its limits, and what each choice costs |
| [Working on Trawl](docs/development.md) | Building, testing, where things are |

## Contributing

Bug reports, ideas and pull requests are welcome: see [Contributing](CONTRIBUTING.md).

## License

[Apache 2.0](LICENSE)
