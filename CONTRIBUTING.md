# Contributing

Bug reports, ideas and pull requests are welcome.

## Report a bug

[Open an issue](https://github.com/Aditya-Tripuraneni/trawl/issues/new/choose). Most useful are the exact command, what you expected, and what you got.
Look at [When something goes wrong](docs/problems.md) first: your message may be explained there. Security problems go [another way](SECURITY.md).

A missing or wrong match is the worst bug that a search can have. If you see one, please report it even if you cannot say how to repeat it.

## Change something

1. For more than a small fix, open an issue first, so that you do not work for nothing.
2. Fork the repository and make a branch. [Working on Trawl](docs/development.md) says how to build and test, and where things are.
3. Add a test that fails without your change.
4. Run `make test`. For C++ code that handles memory or threads, run `make sanitize` as well.
5. Describe in [`CHANGELOG.md`](CHANGELOG.md), under "Unreleased", what users will notice, if anything.
6. Open a pull request. It can be merged once all checks have passed.

## Style

- Go code is formatted with `gofmt`, and C++ code with `clang-format` and the settings in this repository.
- Comments say why, where the code does not show it.
- The title of a commit says what it does, such as "Find new files faster", in at most 72 characters.
- A change that should make something faster comes with measurements from before and after. [`bench/README.md`](bench/README.md) says how to make them.

By contributing, you agree that your work is under the [Apache License 2.0](LICENSE), like the rest.
