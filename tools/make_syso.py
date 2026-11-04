#!/usr/bin/env python3
"""Writes a COFF .syso holding the program icon and manifest, which the Go linker
places in the .exe's resources.

usage: make_syso.py app.ico app.manifest out.syso
"""
import struct
import sys

RT_ICON, RT_GROUP_ICON, RT_MANIFEST = 3, 14, 24
LANG = 0x0409
IMAGE_REL_AMD64_ADDR32NB = 3


def read_ico(path):
    d = open(path, "rb").read()
    _, kind, count = struct.unpack_from("<HHH", d, 0)
    if kind != 1:
        raise SystemExit("not an .ico file")
    images, group = [], struct.pack("<HHH", 0, 1, count)
    for i in range(count):
        w, h, colors, res, planes, bits, size, off = struct.unpack_from("<BBBBHHII", d, 6 + i * 16)
        images.append(d[off:off + size])
        group += struct.pack("<BBBBHHIH", w, h, colors, res, planes, bits, size, i + 1)
    return images, group


def main(ico, manifest, out):
    images, group = read_ico(ico)
    # (type, id, bytes), sorted the way Windows requires: ascending ids at each level.
    leaves = [(RT_ICON, i + 1, img) for i, img in enumerate(images)]
    leaves.append((RT_GROUP_ICON, 1, group))
    leaves.append((RT_MANIFEST, 1, open(manifest, "rb").read()))
    types = sorted({t for t, _, _ in leaves})

    # Lay out: root dir, type dirs, language dirs, data entries, then the data.
    root_size = 16 + 8 * len(types)
    offset = root_size
    type_dir_at = {}
    for t in types:
        type_dir_at[t] = offset
        offset += 16 + 8 * sum(1 for x in leaves if x[0] == t)
    lang_dir_at = {}
    for t, i, _ in leaves:
        lang_dir_at[(t, i)] = offset
        offset += 16 + 8
    entry_at = {}
    for t, i, _ in leaves:
        entry_at[(t, i)] = offset
        offset += 16
    data_at = {}
    for t, i, blob in leaves:
        offset = (offset + 7) & ~7
        data_at[(t, i)] = offset
        offset += len(blob)

    raw = bytearray(offset)
    SUBDIR = 0x80000000

    def directory(at, children):
        struct.pack_into("<IIHHHH", raw, at, 0, 0, 0, 0, 0, len(children))
        for n, (ident, target) in enumerate(children):
            struct.pack_into("<II", raw, at + 16 + 8 * n, ident, target)

    directory(0, [(t, SUBDIR | type_dir_at[t]) for t in types])
    for t in types:
        directory(type_dir_at[t], [(i, SUBDIR | lang_dir_at[(t, i)]) for tt, i, _ in leaves if tt == t])
    relocs = bytearray()
    for t, i, blob in leaves:
        directory(lang_dir_at[(t, i)], [(LANG, entry_at[(t, i)])])
        struct.pack_into("<IIII", raw, entry_at[(t, i)], data_at[(t, i)], len(blob), 0, 0)
        raw[data_at[(t, i)]:data_at[(t, i)] + len(blob)] = blob
        # The linker rewrites this field into an address within the final .exe.
        relocs += struct.pack("<IIH", entry_at[(t, i)], 0, IMAGE_REL_AMD64_ADDR32NB)

    if len(raw) % 2:
        raw.append(0)
    header_size = 20 + 40
    raw_at = header_size
    reloc_at = raw_at + len(raw)
    sym_at = reloc_at + len(relocs)
    count = len(relocs) // 10
    header = struct.pack("<HHIIIHH", 0x8664, 1, 0, sym_at, 1, 0, 0)
    section = struct.pack("<8sIIIIIIHHI", b".rsrc", 0, 0, len(raw), raw_at, reloc_at, 0, count, 0, 0x40000040)
    symbol = struct.pack("<8sIhHBB", b".rsrc", 0, 1, 0, 3, 0)
    with open(out, "wb") as f:
        f.write(header + section + bytes(raw) + bytes(relocs) + symbol + struct.pack("<I", 4))


if __name__ == "__main__":
    main(*sys.argv[1:4])
