"""Writes documents in the form trawl-index reads: trawl.v1.Document messages,
each preceded by its size as a varint. Hand-written to need no packages."""


def _varint(n):
    out = bytearray()
    while n >= 0x80:
        out.append(n & 0x7F | 0x80)
        n >>= 7
    out.append(n)
    return bytes(out)


def _field(number, value):
    return _varint(number << 3 | 2) + _varint(len(value)) + value


def write(out, repo, path, content):
    """Writes one document; `path` and `content` are bytes."""
    message = _field(1, repo.encode()) + _field(2, path) + _field(3, content)
    out.write(_varint(len(message)) + message)
