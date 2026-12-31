# Security

## Report a problem

Please do not describe a security problem in public before there is a fix. [Open an issue](https://github.com/Aditya-Tripuraneni/trawl/issues/new) that
says only that you have found one, without any details. You will then get a private way to send them.

Fixes go into the next release. Older versions do not get any.

## What to expect of Trawl

- On your own computer, only your user can read the index and talk to the servers in the background. Trawl sends nothing anywhere.
- The servers of a [cluster](docs/cluster.md) have no users, no encryption and no limits per client. They are made for a private network. That someone who
  can reach them can search everything is known, and not a bug.
- A repository, a search pattern or an index file that crashes Trawl, or makes it read or write something that it should not, is a bug. Please report it.
