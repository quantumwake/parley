#!/usr/bin/env python3
"""samebody: check that a move of Go declarations between packages changed
no logic (R86 step 1).

For each declaration in the new files it finds the declaration of the same
name in the old files at the base commit, reverses the renames, and
compares the two bodies. String literals are compared as they are, with no
rename reversed, so a rename that reached into a message shows.

The renames come from the bridge files (lines such as `x = work.X` and
`func x(...) { return posttext.X(...) }`) plus --rename old=new pairs for
methods, fields and types.

  scripts/review/samebody.py --base 6455f54 \
    --old pkg/plugin/work.go,pkg/plugin/workadmins.go,pkg/plugin/postline.go,pkg/plugin/verified.go,pkg/plugin/session.go,pkg/plugin/shared.go \
    --new pkg/work/work.go,pkg/posttext/posttext.go \
    --bridge pkg/plugin/workbridge.go,pkg/plugin/posttext.go \
    --qualifier posttext. \
    --rename workLog=WorkLog,moveGate=MoveGate,admins=AdminLookup,apply=Apply,clone=Clone,repeatOf=RepeatOf,givenBack=GivenBack,close=Close,move=Move,adminSet=AdminSet,maxFieldRunes=MaxFieldRunes

Exit 0 when every body and every string is the same, 1 otherwise.
"""
import argparse, difflib, os, re, subprocess, sys, tempfile

ROOT = subprocess.run(['git', 'rev-parse', '--show-toplevel'], capture_output=True, text=True, check=True).stdout.strip()


def decls(text):
    with tempfile.NamedTemporaryFile('w', suffix='.go', delete=False) as f:
        f.write(text)
        path = f.name
    try:
        out = subprocess.run(['go', 'run', './scripts/review/decls', path], cwd=ROOT,
                             capture_output=True, text=True, check=True,
                             env={**os.environ, 'GOFLAGS': '-mod=vendor'}).stdout
    finally:
        os.unlink(path)
    lines = text.split('\n')
    found = {}
    for row in out.splitlines():
        first, last, names = row.split('\t')
        found[names.rstrip(',')] = '\n'.join(lines[int(first) - 1:int(last)])
    return found


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--base', required=True)
    ap.add_argument('--old', required=True)
    ap.add_argument('--new', required=True)
    ap.add_argument('--bridge', default='')
    ap.add_argument('--qualifier', default='')
    ap.add_argument('--rename', default='')
    a = ap.parse_args()

    old = {}
    for p in a.old.split(','):
        text = subprocess.run(['git', 'show', f'{a.base}:{p}'], cwd=ROOT, capture_output=True, text=True, check=True).stdout
        old.update(decls(text))
    new = {}
    for p in a.new.split(','):
        new.update(decls(open(os.path.join(ROOT, p)).read()))

    ren = {}  # new name -> old name
    for p in filter(None, a.bridge.split(',')):
        for line in open(os.path.join(ROOT, p)):
            m = re.match(r'\s*(\w+)\s*=\s*\w+\.(\w+)\s*$', line)
            if m:
                ren[m.group(2)] = m.group(1)
            m = re.match(r'func (\w+)\(.*return \w+\.(\w+)\(', line)
            if m:
                ren[m.group(2)] = m.group(1)
    for pair in filter(None, a.rename.split(',')):
        o, n = pair.split('=')
        ren[n] = o

    def norm(s):
        for q in filter(None, a.qualifier.split(',')):
            s = s.replace(q, '')
        for n, o in sorted(ren.items(), key=lambda x: -len(x[0])):
            s = re.sub(r'\b' + n + r'\b', o, s)
        return s

    lit = re.compile(r'"(?:[^"\\\n]|\\.)*"|`[^`]*`')
    same = bad = 0
    for name, body in new.items():
        orig = old.get('.'.join(norm(x) for x in name.split('.'))) or old.get(name)
        if orig is None:
            print('NEW, with no original:', name)
            bad += 1
            continue
        if lit.findall(orig) != lit.findall(body):
            print('STRINGS DIFFER:', name, [x for x in lit.findall(body) if x not in lit.findall(orig)])
            bad += 1
        if norm(body) == orig:
            same += 1
            continue
        bad += 1
        print('BODY DIFFERS:', name)
        print('\n'.join(list(difflib.unified_diff(orig.split('\n'), norm(body).split('\n'), lineterm='', n=0))[2:]))
    print(f'{same} of {len(new)} declarations have the same body; {bad} findings')
    return 0 if bad == 0 else 1


if __name__ == '__main__':
    sys.exit(main())
