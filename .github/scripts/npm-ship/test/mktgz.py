"""mktgz.py <out.tgz> <member>... [--zero <member>...]

Writes a gzipped tarball of the members named, in the order named. A member is one of

    file:NAME=PATH       a regular file holding the bytes of PATH
    text:NAME=TEXT       a regular file holding TEXT
    dir:NAME             a directory
    symlink:NAME=TARGET  a symbolic link to TARGET
    hardlink:NAME=TARGET a hard link to the member TARGET

The members after `--zero` follow a single 512-byte zero block. GNU tar reads that block as the
end of the archive and node-tar reads on past it, so those members are seen by one parser alone.
The archive then ends with the two zero blocks every reader stops at.

Names are written as given: nothing is normalised, so a name may carry an empty, `.` or `..`
segment, repeat an earlier one, or lie outside package/.
"""
import gzip
import io
import sys
import tarfile

KINDS = {
    "file": tarfile.REGTYPE,
    "text": tarfile.REGTYPE,
    "dir": tarfile.DIRTYPE,
    "symlink": tarfile.SYMTYPE,
    "hardlink": tarfile.LNKTYPE,
}


def member(spec):
    kind, _, rest = spec.partition(":")
    if kind not in KINDS:
        sys.exit(f"mktgz.py: {spec!r} is not a member")
    name, _, value = rest.partition("=")
    info = tarfile.TarInfo(name)
    info.type = KINDS[kind]
    info.mode = 0o755 if kind == "dir" else 0o644
    info.mtime = 499162500
    data = None
    if kind == "file":
        with open(value, "rb") as f:
            data = f.read()
    elif kind == "text":
        data = value.encode()
    elif kind in ("symlink", "hardlink"):
        info.linkname = value
    info.size = len(data) if data is not None else 0
    return info, data


def body(members):
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w", format=tarfile.PAX_FORMAT) as t:
        for info, data in members:
            t.addfile(info, io.BytesIO(data) if data is not None else None)
    raw = buf.getvalue()
    # tarfile closes an archive with two zero blocks padded to a record; every trailing zero
    # block is dropped here so the caller decides where the archive ends.
    while raw.endswith(b"\0" * 512):
        raw = raw[:-512]
    return raw


def main(argv):
    if len(argv) < 2:
        sys.exit(__doc__)
    out, specs = argv[1], argv[2:]
    before, after = specs, []
    if "--zero" in specs:
        i = specs.index("--zero")
        before, after = specs[:i], specs[i + 1 :]
    raw = body([member(s) for s in before])
    if after:
        raw += b"\0" * 512 + body([member(s) for s in after])
    raw += b"\0" * 1024
    with open(out, "wb") as f:
        f.write(gzip.compress(raw, mtime=0))


if __name__ == "__main__":
    main(sys.argv)
