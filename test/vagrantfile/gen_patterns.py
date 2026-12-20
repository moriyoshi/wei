import random, sys
seed = int(sys.argv[1]); n = int(sys.argv[2])
import os
NEST = os.environ.get('NEST') == '1'
random.seed(seed)
VALUES = [
 "1", "2", "0", "-1", "2.5", '"a"', '"abc"', '""', ":a", ":b", "nil", "true", "false", "[]", "[1]", "[1, 2]", "[2, 1]", "[1, 2, 3]",
 "[1, [2, 3]]", '["a", 1]', "[[1, 2], [3, 4]]", "[nil, nil]", "[1, 2, 3, 4]", "[:a, 1, :b, 2]", "{}", "{a: 1}", "{a: 1, b: 2}",
 "{a: {b: 1}}", "{a: [1, 2]}", "{a: nil}", '{"a" => 1}', "{a: 1, b: {c: 2}}", "{b: 1}", "(1..3)", "Opq.new", "Pt.new(1, 2)", "Pt.new(2, 1)",
 "St.new(1, 2)", "St.new(1, [2, 3])", "Dt.new(x: 1, y: 2)", "[[], {}]", "[{a: 1}, {a: 2}]", "[{a: 1}, 5]", "[1, [2, [3]]]", "Float::INFINITY", "String", "[St.new(1, 2), Pt.new(3, 4)]",
]
ATOMS = ["1", "2", "0", "2.5", '"a"', ":a", ":b", "nil", "true", "false", "Integer", "String", "Symbol", "Float", "Array", "Hash", "NilClass", "Numeric", "Object",
         "(1..2)", "(..1)", "(1..)", '("a".."c")', "/a/", "->(x) { x.is_a?(Integer) }", "Pt", "St", "Dt", "Comparable"]
state = {"nvar": 0}
def newvar():
    state["nvar"] += 1
    return "v%d" % state["nvar"]
def pat(d, binding_ok=True):
    r = random.random()
    if d <= 0 or r < 0.25:
        k = random.random()
        if k < 0.5 or not binding_ok: 
            return random.choice(ATOMS) if k < 0.4 or not binding_ok else "_"
        return newvar()
    if r < 0.40:
        return alt(d)
    if r < 0.50 and binding_ok:
        return "%s => %s" % (pat(d - 1, binding_ok), newvar())
    if r < 0.56:
        return random.choice(["^pinx", "^(piny + 1)", "^@piniv", "^$pingv"])
    if r < 0.72:
        return arr(d, binding_ok)
    if r < 0.80:
        return find(d, binding_ok)
    return hsh(d, binding_ok)
def alt(d):
    k = random.randint(2, 3)
    return " | ".join(pat_noalt(d - 1) for _ in range(k))
def pat_noalt(d):
    p = pat(d, binding_ok=False)
    return p
def arr(d, b):
    const = random.choice(["", "", "", "", "Pt", "St", "Array"])
    nreq = random.randint(0, 3); npost = random.randint(0, 2)
    rest = random.random() < 0.5
    parts = [pat(d - 1, b) for _ in range(nreq)]
    if rest:
        parts.append(random.choice(["*", "*" + newvar()]) if b else "*")
        parts += [pat(d - 1, b) for _ in range(npost)]
    body = ", ".join(parts)
    if const:
        return "%s[%s]" % (const, body)
    if random.random() < 0.15 and parts:
        return body if not rest or True else "[" + body + "]"
    return "[" + body + "]"
def find(d, b):
    n = random.randint(1, 2)
    l = random.choice(["*", "*" + newvar()]) if b else "*"
    r = random.choice(["*", "*" + newvar()]) if b else "*"
    return "[%s, %s, %s]" % (l, ", ".join(pat(d - 1, b) for _ in range(n)), r)
def hsh(d, b):
    const = random.choice(["", "", "", "Dt", "St", "Hash"])
    keys = random.sample(["a", "b", "c", "x", "y"], random.randint(0, 3))
    parts = []
    for k in keys:
        if random.random() < 0.3 and b:
            parts.append("%s:" % k)   # binds a local with the key's name
            state.setdefault("kvars", set()).add(k)
        else:
            parts.append("%s: %s" % (k, pat(d - 1, b)))
    r = random.random()
    if r < 0.15: parts.append("**nil")
    elif r < 0.30 and b: parts.append("**" + newvar())
    body = ", ".join(parts)
    if const:
        return "%s(%s)" % (const, body) if random.random() < 0.5 else "%s[%s]" % (const, body)
    return "{" + body + "}"
cases = []
for i in range(n):
    state["nvar"] = 0; state["kvars"] = set()
    p = pat(3)
    vars = ["v%d" % j for j in range(1, state["nvar"] + 1)] + sorted(state["kvars"])
    vals = random.sample(VALUES, 5)
    cases.append((i, p, vars, vals))
if len(sys.argv) > 3 and sys.argv[3] == "pats":
    for i, p, vars, vals in cases:
        print("%d\t%s" % (i, p))
    sys.exit(0)
valid = None
if len(sys.argv) > 3:
    valid = set(int(x) for x in open(sys.argv[3]).read().split())
out = []
out.append("""class Pt
  attr_reader :x, :y
  def initialize(x, y); @x = x; @y = y; end
  def deconstruct = [x, y]
  def deconstruct_keys(keys) = {x: x, y: y}
  def inspect = "Pt(#{x},#{y})"
end
class Opq; def inspect = "#<Opq>"; end
St = Struct.new(:a, :b)
Dt = Data.define(:x, :y)
pinx = 1
piny = 1
@piniv = 2
$pingv = :a
""")
for i, p, vars, vals in cases:
    if valid is not None and i not in valid: continue
    decl = "".join("%s = nil; " % v for v in vars)
    rep = "[" + ", ".join(vars) + "]" if vars else "[]"
    for v in vals:
        if NEST:
            out.append('t("%d") { %s[0].map { case %s; in %s then [:y, %s]; else [:n, %s]; end }.first }' % (i, decl, v, p, rep, rep))
        else:
            out.append('t("%d") { %scase %s; in %s then [:y, %s]; else [:n, %s]; end }' % (i, decl, v, p, rep, rep))
    out.append('t("%dp") { %s(%s in %s) ? [:y, %s] : [:n, %s] }' % (i, decl, vals[0], p, rep, rep))
print("\n".join(out))
