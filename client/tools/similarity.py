#!/usr/bin/env python3
"""Compare every .go file of this client with every file of a reference tree it must not resemble.

For each pair it reports
  run  - the longest run of consecutive identical normalised lines (whitespace collapsed; blank lines, comments,
         lines of only brackets/punctuation, the package clause and import lists skipped)
  jac  - Jaccard similarity of the two files' sets of 5-token shingles (comments removed)
A pair fails when run >= 6 or jac >= 0.15.

usage: similarity.py <client dir> <reference dir> <report file> [--skip-glob PATTERN ...]
"""
import fnmatch, os, re, sys

TOKEN = re.compile(r'`[^`]*`|"(?:\\.|[^"\\])*"|\'(?:\\.|[^\'\\])*\'|[A-Za-z_][A-Za-z0-9_]*|\d[\w.]*|:=|==|!=|<=|>=|&&|\|\||<-|\+\+|--|\.\.\.|\S')
BLOCK_COMMENT = re.compile(r'/\*.*?\*/', re.S)
LINE_COMMENT = re.compile(r'//[^\n]*')
TRIVIAL = re.compile(r'^[\s{}()\[\],;]*$')
RUN_MAX, JAC_MAX = 6, 0.15


def strip_comments(src):
    # good enough for Go: comment markers inside string literals are rare and only make the check stricter
    return LINE_COMMENT.sub('', BLOCK_COMMENT.sub('', src))


IMPORTS = re.compile(r'^\s*import\s*\((.*?)^\s*\)|^\s*import\s+[^\n]*$|^\s*package\s+\w+\s*$', re.S | re.M)


def lines_of(src):
    # the package clause and import lists are left out: gofmt sorts standard-library names, so any two Go files that
    # use the same packages share those lines
    out = []
    for ln in IMPORTS.sub('', strip_comments(src)).split('\n'):
        ln = ' '.join(ln.split())
        if ln and not TRIVIAL.match(ln):
            out.append(ln)
    return out


def shingles(src, n=5):
    toks = TOKEN.findall(strip_comments(src))
    return {tuple(toks[i:i + n]) for i in range(len(toks) - n + 1)}


def longest_run(a, b):
    where = {}
    for j, ln in enumerate(b):
        where.setdefault(ln, []).append(j)
    best, prev = 0, {}
    for ln in a:
        cur = {}
        for j in where.get(ln, ()):
            v = prev.get(j - 1, 0) + 1
            cur[j] = v
            if v > best:
                best = v
        prev = cur
    return best


def go_files(root, keep):
    for d, _, fs in os.walk(root):
        for f in sorted(fs):
            p = os.path.join(d, f)
            if f.endswith('.go') and keep(os.path.relpath(p, root)):
                yield p


def main():
    args = sys.argv[1:]
    skip = []
    while '--skip-glob' in args:
        i = args.index('--skip-glob')
        skip.append(args[i + 1])
        del args[i:i + 2]
    client, ref, report = args
    mine = list(go_files(client, lambda r: True))
    theirs = list(go_files(ref, lambda r: not any(fnmatch.fnmatch(os.path.basename(r), g) for g in skip)))
    load = lambda p: open(p, encoding='utf-8', errors='replace').read()
    ref_data = [(p, lines_of(s), shingles(s)) for p in theirs for s in [load(p)]]
    rows, bad = [], []
    for p in mine:
        s = load(p)
        la, sa = lines_of(s), shingles(s)
        worst_run = worst_jac = (0, '')
        for q, lb, sb in ref_data:
            run = longest_run(la, lb)
            jac = len(sa & sb) / len(sa | sb) if sa or sb else 0.0
            name = os.path.relpath(q, ref)
            if run > worst_run[0]:
                worst_run = (run, name)
            if jac > worst_jac[0]:
                worst_jac = (jac, name)
            if run >= RUN_MAX or jac >= JAC_MAX:
                bad.append((os.path.relpath(p, client), name, run, jac))
        rows.append((os.path.relpath(p, client), worst_run, worst_jac))
    with open(report, 'w') as f:
        f.write(f'client files: {len(mine)}   reference files: {len(theirs)}   pairs: {len(mine) * len(theirs)}\n')
        f.write(f'limits: identical-line run < {RUN_MAX}, 5-token Jaccard < {JAC_MAX}\n')
        f.write('lines compared with whitespace collapsed; blank lines, comments, bracket-only lines, package clause and import lists skipped\n')
        f.write('Jaccard over sets of 5 consecutive tokens, comments removed (imports included)\n\n')
        f.write(f'{"client file":28} {"max run":>7}  {"(against)":34} {"max jac":>7}  (against)\n')
        for name, (r, rn), (j, jn) in rows:
            f.write(f'{name:28} {r:7d}  {rn:34} {j:7.4f}  {jn}\n')
        f.write('\n' + (f'FAIL: {len(bad)} pair(s) over a limit\n' + ''.join(f'  {a} vs {b}: run {r}, jac {j:.4f}\n' for a, b, r, j in bad) if bad else 'PASS: every pair is below both limits\n'))
    print(open(report).read().splitlines()[-1] if not bad else f'FAIL {len(bad)}')
    for a, b, r, j in bad:
        print(f'  {a} vs {b}: run {r}, jac {j:.4f}')
    return 1 if bad else 0


if __name__ == '__main__':
    sys.exit(main())
