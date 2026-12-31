# Changelog

What users notice in each version. The format is that of [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the numbers follow
[Semantic Versioning](https://semver.org/). Before 1.0, a new minor version can change how something works.

## [Unreleased]

## [0.1.0] - 2026-12-30

The first release.

### Added

- `trawl PATTERN` searches the git project that you are in. The first search builds an index, and later ones use it.
- `trawl -setup` connects Claude Code, Codex and Cursor, and `trawl -mcp` serves any other agent that speaks the Model Context Protocol.
- Servers for many repositories, with shards, replicas, a web page and a JSON API, for Docker and Kubernetes.
- Archives for macOS and Linux on Arm and x86 processors, and a Homebrew formula.

[Unreleased]: https://github.com/Aditya-Tripuraneni/trawl/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/Aditya-Tripuraneni/trawl/releases/tag/v0.1.0
