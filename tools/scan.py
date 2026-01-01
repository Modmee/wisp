#!/usr/bin/env python3
"""Secret + personal-data + identifier scan of a source tree, release packages, binaries and git metadata.

  scan.py --ids IDFILE --allow ALLOWFILE [--git REPO --git-identity "Name <mail>" --git-date 2026-01-01T00:00:00+0000]
          [--report OUT] PATH [PATH ...]

PATH may be a folder, a single file, or a package (.zip, .tar.gz, .tgz, .tar.xz): packages are unpacked into a temp
folder and scanned file by file. Every file is checked:
  - by name: private keys, keystores, .env files, other forbidden names
  - text files by content: secret patterns (cloud/API tokens, private key blocks, JWTs, credential assignments),
    high-entropy strings (base64-ish >= 32 chars with entropy >= 4.5, hex >= 40 chars), e-mail addresses (other than
    reserved test domains), phone numbers outside fictional ranges, 17-20 digit ids, public IPv4 addresses, and every
    pattern in IDFILE (names, handles, hosts, paths that must not appear)
  - binary files: the printable strings in them (ASCII and UTF-16LE runs of >= 5 characters) get the same checks except
    entropy (binaries are full of random-looking data)
--git adds the repository's metadata (--git-extra: further repos, without the identity/date rule): every commit's author, committer, dates and message, branch/tag names, local
config and remotes; commits must carry exactly --git-identity and --git-date, and there must be no remote.

IDFILE is private and is never part of the scanned tree (it contains the very words it searches for). Lines:
  re<TAB>regex[<TAB>anything]   lit<TAB>text[<TAB>anything]   rm<TAB>path regex[<TAB>anything]  (# = comment)
ALLOWFILE lines: category<TAB>path regex<TAB>match regex<TAB>justification. A hit that matches one is "justified" and
listed with its reason. The last line of the report is: RESULT: N unjustified hits (M justified). Exit 1 when N > 0.
"""
import argparse, bisect, math, os, re, shutil, subprocess, sys, tarfile, tempfile, zipfile
from collections import Counter

LOCKS = {'package-lock.json', 'go.sum', 'yarn.lock', 'npm-shrinkwrap.json'}
FORBIDDEN_FILE = re.compile(r'(^|/)(\.env(\..*)?|google-services\.json|local\.properties|id_(rsa|ed25519|ecdsa)|.*\.(jks|keystore|p12|pfx|key|pem))$')

SECRETS = [
    ('private-key', re.compile(r'-----BEGIN (?:RSA |EC |OPENSSH |DSA |ENCRYPTED )?PRIVATE KEY-----')),
    ('aws-key', re.compile(r'\b(?:AKIA|ASIA)[0-9A-Z]{16}\b')),
    ('github-token', re.compile(r'\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36}\b|\bgithub_pat_[A-Za-z0-9_]{50,}')),
    ('slack-token', re.compile(r'\bxox[abposr]-[A-Za-z0-9-]{10,}')),
    ('slack-webhook', re.compile(r'hooks\.slack\.com/services/T[A-Z0-9]+/B[A-Z0-9]+/[A-Za-z0-9]+')),
    ('discord-token', re.compile(r'\b[MNO][A-Za-z\d_-]{23,25}\.[A-Za-z\d_-]{6}\.[A-Za-z\d_-]{27,38}\b')),
    ('discord-webhook', re.compile(r'discord(?:app)?\.com/api/webhooks/\d+/[A-Za-z0-9_-]{20,}')),
    ('telegram-token', re.compile(r'\b\d{8,10}:AA[A-Za-z0-9_-]{33}\b')),
    ('google-api-key', re.compile(r'\bAIza[0-9A-Za-z_-]{35}\b')),
    ('google-oauth-secret', re.compile(r'\bGOCSPX-[A-Za-z0-9_-]{20,}')),
    ('google-oauth-client', re.compile(r'\b\d{8,14}-[a-z0-9]{32}\.apps\.googleusercontent\.com\b')),
    ('openai-key', re.compile(r'\bsk-(?:proj-|svcacct-)?[A-Za-z0-9_-]{32,}')),
    ('anthropic-key', re.compile(r'\bsk-ant-[A-Za-z0-9_-]{20,}')),
    ('openrouter-key', re.compile(r'\bsk-or-v1-[a-f0-9]{40,}')),
    ('stripe-key', re.compile(r'\b(?:sk|rk)_live_[A-Za-z0-9]{20,}')),
    ('telnyx-key', re.compile(r'\bKEY[0-9A-F]{32}_[A-Za-z0-9]{20,}')),
    ('twilio-key', re.compile(r'\bSK[0-9a-f]{32}\b')),
    ('elevenlabs-key', re.compile(r'\bsk_[a-f0-9]{48}\b')),
    ('xai-key', re.compile(r'\bxai-[A-Za-z0-9]{40,}')),
    ('groq-key', re.compile(r'\bgsk_[A-Za-z0-9]{40,}')),
    ('hf-token', re.compile(r'\bhf_[A-Za-z0-9]{30,}')),
    ('jwt', re.compile(r'\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}')),
    ('url-credentials', re.compile(r'\b[a-z][a-z0-9+.-]*://[^/\s:@"\'`]{1,64}:[^/\s@"\'`]{6,}@[A-Za-z0-9.-]+')),
    ('credential-assign', re.compile(r'''(?i)\b(?:api[_-]?key|secret|token|passw(?:or)?d|client[_-]?secret|auth)\w{0,20}["']?\s*[:=]\s*["']([A-Za-z0-9_\-+/=.]{20,})["']''')),
]
B64 = re.compile(r'[A-Za-z0-9+/_=-]{32,}')
HEX = re.compile(r'\b[a-fA-F0-9]{40,}\b')
PERSONAL = [
    ('email', re.compile(r'\b[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}\b')),
    ('phone', re.compile(r'(?<![\w.+-])(?:\+\d{1,3}[ .-]?\(?\d{1,4}\)?(?:[ .-]?\d{2,4}){2,4}|\(?\d{3}\)?[ .-]\d{3}[ .-]\d{4}|0\d{3,4} \d{3} ?\d{3,4})(?![\w.-])')),
    ('snowflake', re.compile(r'(?<![\w.])\d{17,20}(?![\w.])')),
    ('ipv4', re.compile(r'(?<![\w.])(?:\d{1,3}\.){3}\d{1,3}(?![\w.])')),
]
FICTIONAL_EMAIL = re.compile(r'@(?:[\w-]+\.)*(?:example\.(?:com|org|net)|example|test|invalid|localhost|x\.y|a\.b)$', re.I)
PRIVATE_IP = re.compile(r'^(?:127\.|10\.|192\.168\.|0\.|255\.|169\.254\.|172\.(?:1[6-9]|2\d|3[01])\.|203\.0\.113\.|198\.51\.100\.|192\.0\.2\.)')
STRINGS = re.compile(rb'[\x20-\x7e]{5,}')
STRINGS16 = re.compile(rb'(?:[\x20-\x7e]\x00){5,}')


def entropy(s):
    c = Counter(s); n = len(s)
    return -sum(v / n * math.log2(v / n) for v in c.values())


def fictional_phone(raw):
    d = re.sub(r'\D', '', raw)
    if len(d) < 10 or len(d) > 15:
        return True
    if raw.strip()[0] != '+' and not re.search(r'[ ()-]', raw):
        return True
    if re.search(r'(?:^1|^)\d{3}555(?:01\d\d|\d{4})$', d):
        return True
    if re.search(r'^44(?:7700900\d{3}|20794600\d\d|1134960\d{3}|0+$)', d) or d.startswith('4490'):
        return True
    if len(set(d[-7:])) <= 2 or d.endswith('1234567') or d.endswith('345678'):
        return True
    return False


def valid_ip(s):
    return all(0 <= int(p) <= 255 for p in s.split('.'))


def load_allow(path):
    out = []
    for ln in open(path, encoding='utf-8'):
        ln = ln.rstrip('\n')
        if not ln.strip() or ln.startswith('#'):
            continue
        cat, prx, mrx, why = ln.split('\t')
        out.append((cat, re.compile(prx), re.compile(mrx), why))
    return out


def load_ids(path):
    pats, rms = [], []
    for ln in open(path, encoding='utf-8'):
        ln = ln.rstrip('\n')
        if not ln.strip() or ln.startswith('#'):
            continue
        parts = ln.split('\t')
        kind, pat = parts[0], parts[1]
        if kind == 'lit':
            pats.append(re.compile(re.escape(pat)))
        elif kind == 're':
            pats.append(re.compile(pat))
        elif kind == 'rm':
            rms.append(re.compile(pat))
    return pats, rms


class Scan:
    def __init__(self, ids, rms, allow):
        self.ids, self.rms, self.allow = ids, rms, allow
        self.hits = []  # (scope, cat, rel, line, match, reason|None)
        self.files = Counter()

    def add(self, scope, cat, rel, line, m):
        reason = None
        for acat, prx, mrx, why in self.allow:
            if acat == cat and prx.search(rel) and mrx.search(m):
                reason = why
                break
        self.hits.append((scope, cat, rel, line, m[:120], reason))

    def text(self, scope, rel, txt, binary=False, lock=False):
        starts = [0] + [m.end() for m in re.finditer('\n', txt)]
        lineno = lambda pos: bisect.bisect_right(starts, pos)
        for cat, rx in SECRETS:
            for m in rx.finditer(txt):
                self.add(scope, 'secret:' + cat, rel, lineno(m.start()), m.group())
        for rx in self.ids:
            for m in rx.finditer(txt):
                self.add(scope, 'identifier', rel, lineno(m.start()), m.group())
        if lock:
            return
        if not binary:
            for m in B64.finditer(txt):
                s = m.group()
                if entropy(s) >= 4.5 and re.search(r'\d', s) and re.search(r'[A-Z]', s) and re.search(r'[a-z]', s):
                    self.add(scope, 'entropy:b64', rel, lineno(m.start()), s)
            for m in HEX.finditer(txt):
                if entropy(m.group()) >= 3.7:
                    self.add(scope, 'entropy:hex', rel, lineno(m.start()), m.group())
        for cat, rx in PERSONAL:
            for m in rx.finditer(txt):
                s = m.group()
                if cat == 'email' and FICTIONAL_EMAIL.search(s):
                    continue
                if cat == 'phone' and fictional_phone(s):
                    continue
                if cat == 'ipv4' and (not valid_ip(s) or PRIVATE_IP.search(s)):
                    continue
                self.add(scope, 'personal:' + cat, rel, lineno(m.start()), s)

    def file(self, scope, full, rel):
        self.files[scope] += 1
        relp = rel.replace(os.sep, '/')
        if FORBIDDEN_FILE.search(relp):
            self.add(scope, 'forbidden-file', relp, 0, os.path.basename(relp))
        for rx in self.rms:
            if rx.search(relp):
                self.add(scope, 'forbidden-file', relp, 0, relp)
        for rx in self.ids:  # the file name itself
            for m in rx.finditer(relp):
                self.add(scope, 'identifier-in-name', relp, 0, m.group())
        if os.path.islink(full):
            return
        raw = open(full, 'rb').read()
        if b'\0' in raw[:8192]:
            parts = [m.group().decode('ascii') for m in STRINGS.finditer(raw)]
            parts += [m.group().decode('utf-16-le') for m in STRINGS16.finditer(raw)]
            self.text(scope, relp, '\n'.join(parts), binary=True)
        else:
            self.text(scope, relp, raw.decode('utf-8', 'replace'), lock=os.path.basename(relp) in LOCKS)

    def tree(self, scope, root):
        for dp, dns, fns in os.walk(root):
            dns[:] = [d for d in dns if d != '.git']
            for fn in fns:
                full = os.path.join(dp, fn)
                self.file(scope, full, os.path.relpath(full, root))

    def git(self, repo, identity, date, scope='git'):
        g = lambda *a: subprocess.run(['git', '-C', repo, *a], capture_output=True, text=True).stdout
        log = g('log', '--all', '--format=%H%n%an <%ae>%n%cn <%ce>%n%aI%n%cI%n%B%n--end--')
        self.files[scope] += 1
        # commit ids are hashes, not secrets: scan everything else in the log
        self.text(scope, 'git-log', re.sub(r'(?m)^[0-9a-f]{40}$', '<commit>', log))
        blocks = [b.strip('\n') for b in log.split('--end--') if b.strip()]
        for b in blocks:
            lines = b.split('\n')
            sha, author, committer, adate, cdate = lines[:5]
            for who, val in (('author', author), ('committer', committer)):
                if identity and val != identity:
                    self.add(scope, 'git:identity', f'commit {sha[:12]}', 0, f'{who} {val}')
            for which, val in (('author-date', adate), ('committer-date', cdate)):
                if date and val.replace('Z', '+00:00') != date.replace('+0000', '+00:00'):
                    self.add(scope, 'git:date', f'commit {sha[:12]}', 0, f'{which} {val}')
        for name, out in (('git-refs', g('for-each-ref', '--format=%(refname)')), ('git-config', g('config', '--local', '--list')),
                          ('git-files', g('ls-files'))):
            self.files[scope] += 1
            self.text(scope, name, out)
        remotes = g('remote').split()
        if remotes:
            self.add(scope, 'git:remote', 'git-config', 0, ' '.join(remotes))
        gd = os.path.join(repo, '.git')
        for extra in ('description', 'info/exclude', 'HEAD', 'config'):
            p = os.path.join(gd, extra)
            if os.path.exists(p):
                self.file(scope, p, '.git/' + extra)
        hooks = os.path.join(gd, 'hooks')
        if os.path.isdir(hooks):
            for h in os.listdir(hooks):
                if not h.endswith('.sample'):
                    self.add(scope, 'git:hook', '.git/hooks/' + h, 0, h)


def unpack(path, into):
    if path.endswith('.zip'):
        with zipfile.ZipFile(path) as z:
            z.extractall(into)
    else:
        with tarfile.open(path) as t:
            t.extractall(into, filter='data')


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--ids', required=True)
    ap.add_argument('--allow', required=True)
    ap.add_argument('--git')
    ap.add_argument('--git-identity')
    ap.add_argument('--git-date')
    ap.add_argument('--git-extra', action='append', default=[], help='more repos: metadata scanned for secrets/identifiers only')
    ap.add_argument('--report')
    ap.add_argument('paths', nargs='*')
    a = ap.parse_args()
    ids, rms = load_ids(a.ids)
    sc = Scan(ids, rms, load_allow(a.allow))
    tmp = tempfile.mkdtemp(prefix='scan-')
    try:
        for p in a.paths:
            name = os.path.basename(p.rstrip('/'))
            if os.path.isfile(p) and re.search(r'\.(zip|tar\.gz|tgz|tar\.xz)$', p):
                d = os.path.join(tmp, name)
                os.makedirs(d)
                unpack(p, d)
                sc.tree(f'package:{name}', d)
            elif os.path.isdir(p):
                sc.tree(f'tree:{name}', p)
            else:
                sc.files[f'file:{name}'] += 0
                sc.file(f'file:{name}', p, name)
        if a.git:
            sc.git(a.git, a.git_identity, a.git_date)
        for extra in a.git_extra:
            sc.git(extra, None, None, scope='git:' + os.path.basename(os.path.abspath(extra)))
    finally:
        shutil.rmtree(tmp, ignore_errors=True)

    bad = [h for h in sc.hits if h[5] is None]
    ok = [h for h in sc.hits if h[5] is not None]
    out = []
    out.append('scopes scanned:')
    for s, n in sc.files.items():
        nb = sum(1 for h in bad if h[0] == s)
        nj = sum(1 for h in ok if h[0] == s)
        out.append(f'  {s}: {n} files, {nb} unjustified, {nj} justified')
    out.append('')
    out.append(f'UNJUSTIFIED ({len(bad)}):')
    for h in bad:
        out.append(f'  [{h[1]}] {h[0]} {h[2]}:{h[3]}  {h[4]!r}')
    out.append('')
    out.append(f'JUSTIFIED ({len(ok)}), grouped:')
    groups = Counter((h[1], h[5]) for h in ok)
    for (cat, why), n in sorted(groups.items()):
        out.append(f'  {n:6d} x [{cat}] {why}')
        seen = Counter(h[4] for h in ok if h[1] == cat and h[5] == why)
        out.append('           matches: ' + ', '.join(f'{m!r} x{c}' for m, c in seen.most_common(12)) + (' ...' if len(seen) > 12 else ''))
    out.append('')
    out.append(f'RESULT: {len(bad)} unjustified hits ({len(ok)} justified)')
    text = '\n'.join(out) + '\n'
    if a.report:
        with open(a.report, 'w', encoding='utf-8') as f:
            f.write(text)
    print(text if len(text) < 20000 else text[:8000] + '\n...\n' + text[-3000:])
    sys.exit(1 if bad else 0)


if __name__ == '__main__':
    main()
