#!/usr/bin/env python3
"""mkzip.py BASE DIR OUT.zip: zip BASE/DIR (sorted, fixed 2026-01-01 timestamps, unix modes kept) -> OUT.zip"""
import os, sys, zipfile
base, top, out = sys.argv[1:4]
files = []
for dp, dns, fns in os.walk(os.path.join(base, top)):
    dns.sort()
    files += [os.path.join(dp, f) for f in sorted(fns)]
with zipfile.ZipFile(out, 'w', zipfile.ZIP_DEFLATED, compresslevel=9) as z:
    for f in sorted(files):
        rel = os.path.relpath(f, base).replace(os.sep, '/')
        zi = zipfile.ZipInfo(rel, (2026, 1, 1, 0, 0, 0))
        zi.external_attr = (os.stat(f).st_mode & 0o777 | 0o100000) << 16
        zi.compress_type = zipfile.ZIP_DEFLATED
        with open(f, 'rb') as fh:
            z.writestr(zi, fh.read())
