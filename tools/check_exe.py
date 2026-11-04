#!/usr/bin/env python3
"""Checks the built .exe: x64, windowed, with a readable icon and manifest."""
import struct
import sys

d = open(sys.argv[1], "rb").read()
pe = struct.unpack_from("<I", d, 0x3C)[0]
machine, nsec = struct.unpack_from("<HH", d, pe + 4)
opt = struct.unpack_from("<H", d, pe + 20)[0]
subsystem = struct.unpack_from("<H", d, pe + 24 + 68)[0]
assert machine == 0x8664, "not x64"
assert subsystem == 2, "not a windowed program"
secs = {}
for i in range(nsec):
    o = pe + 24 + opt + i * 40
    name = d[o:o + 8].rstrip(b"\0").decode()
    vsize, va, rawsize, rawptr = struct.unpack_from("<IIII", d, o + 8)
    secs[name] = (va, rawptr, rawsize)
assert ".rsrc" in secs, "no resources"
rsrc_dir_rva, rsrc_dir_size = struct.unpack_from("<II", d, pe + 24 + 112 + 2 * 8)
va, rawptr, rawsize = secs[".rsrc"]
assert rsrc_dir_rva == va, "resource directory not set"


def entries(off):
    named, ids = struct.unpack_from("<HH", d, rawptr + off + 12)
    return [struct.unpack_from("<II", d, rawptr + off + 16 + 8 * n) for n in range(named + ids)]


found = {}
for t, a in entries(0):
    for i, b in entries(a & 0x7FFFFFFF):
        for lang, c in entries(b & 0x7FFFFFFF):
            rva, size = struct.unpack_from("<II", d, rawptr + c)
            found[(t, i)] = d[rawptr + rva - va:rawptr + rva - va + size]

icons = [v for (t, _), v in found.items() if t == 3]
assert icons and all(v[:8] == b"\x89PNG\r\n\x1a\n" or v[:4] == b"\x28\0\0\0" for v in icons), "bad icon data"
group = found[(14, 1)]
assert struct.unpack_from("<HHH", group, 0)[2] == len(icons), "icon group mismatch"
assert b"PerMonitorV2" in found[(24, 1)], "bad manifest"
print(f"OK: x64 windowed program, {len(icons)} icon sizes, manifest {len(found[(24, 1)])} bytes, {len(d)/1e6:.1f} MB")
