#!/usr/bin/env python3
# The syntax differential test of the built-in Ruby.
#
# snippets.py has small programs by feature; gen.py puts each into six places (statement, method,
# block, argument with live temporaries around it, string interpolation, lambda) as one `t(...)` test
# line each. validate.rb keeps what Ruby 3.4 accepts. The lines were run with the built-in Ruby
# and with Ruby 3.4; the snippets that give the same results are in
# internal/vagrantfile/testdata/core/syntax_*.rb (their .out files are made by Ruby 3.4:
# test/vagrantfile/run.sh --update). known_differences.txt is what differed at the end, each
# of which is either an error that says what is missing (another Ruby is used), or a loud error, or
# a limitation written down in docs/cli.md.
#   python3 -W ignore gen.py && ruby validate.rb candidates.json   (then run every line twice and compare)
import json, re, sys
sys.path.insert(0, ".")
from snippets import S

CONST_DEF = re.compile(r'\bclass\b|\bmodule\b|\b[A-Z][A-Za-z0-9_]*\s*(\|\|)?=[^=~>]|Data\.define|Struct\.new\(|Module\.new|Class\.new|\bBEGIN\b|\bEND\b|^alias \$')

def wrap(ctx, n, code):
    """The text of one test line for snippet CODE in context CTX (N makes names unique)."""
    body = "begin\n" + code + "\nend"
    if code.startswith("<<") or "\n" in code:
        body = "begin\n" + code + "\nend" if not code.rstrip().endswith("\n") else "begin\n" + code + "end"
    if ctx == "stmt":
        return 't("%s") {\n%s\n}' % (n, body)
    if ctx == "meth":
        return 'def m_%s\n%s\nend\nt("%s") { m_%s }' % (n.replace(".", "_"), body, n, n.replace(".", "_"))
    if ctx == "blk":
        return 't("%s") { [1].map { |_z|\n%s\n}.first }' % (n, body)
    if ctx == "arg":
        return 't("%s") { [0, 1].push(2, (\n%s\n), 3, (\n%s\n)) }' % (n, body, body)
    if ctx == "interp":
        return 't("%s") { "<#{\n%s\n}>" }' % (n, body)
    if ctx == "lam":
        return 't("%s") { ->(q) {\n%s\n}.call(1) }' % (n, body)
    raise ValueError(ctx)

def main():
    out = []
    for feat, snippets in S.items():
        for i, code in enumerate(snippets):
            ctxs = ["stmt"] if CONST_DEF.search(code) else ["stmt", "meth", "blk", "arg", "interp", "lam"]
            if re.search(r'\bdef\b', code) and not CONST_DEF.search(code):
                ctxs = ["stmt", "blk", "interp"]    # a def in a def or in an argument list is fine in Ruby but its names collide
            if "__method__" in code or "binding" in code or "__LINE__" in code or "caller" in code:
                ctxs = ["stmt"]
            for ctx in ctxs:
                out.append({"feature": feat, "id": "%s.%d.%s" % (feat[:6], i, ctx), "ctx": ctx, "code": wrap(ctx, "%s.%d.%s" % (feat[:6], i, ctx), code)})
    json.dump(out, open("candidates.json", "w"))
    print(len(out), "candidates")
main()
