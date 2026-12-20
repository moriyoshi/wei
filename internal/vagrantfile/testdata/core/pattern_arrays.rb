# ruby>=3.0
# Pattern matching: array and find patterns.
def a(v)
  case v
  in [] then :empty
  in [x] then [:one, x]
  in [Integer => x, Integer => y] then [:ints, x, y]
  in [String, *] then :starts_with_string
  in [*, :end] then :ends_with_end
  in [first, *mid, last] then [:many, first, mid, last]
  end
end
t { a([]) }
t { a([1]) }
t { a([1, 2]) }
t { a(["s", 1, 2]) }
t { a([1, 2, :end]) }
t { a([1, 2, 3, 4]) }
t { a([1, 2, 3]) }
t { a(5) }
t { a(nil) }
t { a({}) }

def b(v)
  case v
  in [Integer, Integer] | [String, String] then :pair
  in [[x, y], z] then [x, y, z]
  in [a, [b, [c]]] then [a, b, c]
  in [1, *r] then r
  in [*r, 9] then r
  end
end
t { b([1, 2]) }
t { b(["a", "b"]) }
t { b([[1, 2], 3]) }
t { b([5, [6, [7]]]) }
t { b([1, 2, 3]) }
t { b([4, 5, 9]) }
t { b([4, 5, 8]) }

# without brackets
t { case [1, 2]; in a, b then [a, b] end }
t { case [1, 2, 3]; in a, *r then [a, r] end }
t { case [1, 2, 3]; in *r, c then [r, c] end }
t { case [1, [2, 3]]; in a, [b, c] then [a, b, c] end }
t { case [1, 2]; in Integer => a, Integer => b then a + b end }
t { case [1]; in a, then a end }
t { case [1, 2]; in a, then a end }
t { case [1, 2]; in [a,] then a end }
t { case [1, 2]; in [a, *] then a end }
t { case [1, 2]; in [*, b] then b end }
t { case [1, 2]; in [*] then :any end }
t { case []; in [*] then :any end }
t { case [1, 2, 3, 4, 5]; in [a, b, *c, d] then [a, b, c, d] end }
t { case [1, 2]; in [a, b, *c, d] then [a, b, c, d] else :short end }
t { case [1, 2, 3]; in [a, *c, d] then [a, c, d] end }
t { case [1, 2]; in [a, *c, d] then [a, c, d] end }

# the rest is a new array
t { src = [1, 2, 3]; case src; in [_, *r] then r << 4; src end }

# nested with hashes
t { case [{a: 1}, {b: 2}]; in [{a:}, {b:}] then [a, b] end }
t { case {list: [1, 2, 3]}; in {list: [first, *]} then first end }
t { case [[1, 2], [3, 4]]; in [[a, b], [c, d]] then [a, b, c, d] end }
t { case [1, 2]; in a, b then [a, b] end }
# find patterns
t { case [1, 2, 3, 4]; in [*, 3, *] then :has3 end }
t { case [1, 2, 3, 4]; in [*, 9, *] then :has9 else :no end }
t { case [1, 2, 3, 4]; in [*pre, 3, *post] then [pre, post] end }
t { case [1, 2, 3, 4]; in [*pre, 2, 3, *post] then [pre, post] end }
t { case [1, 2, 3, 4]; in [*pre, 3, 4, *post] then [pre, post] end }
t { case [1, 2, 3, 4]; in [*pre, 1, 2, *post] then [pre, post] end }
t { case [1, 2, 3, 4]; in [*pre, Integer => a, Integer => b, *] if a + b == 7 then [pre, a, b] end }
t { case [1, "x", :y, 2.5]; in [*, String => s, Symbol => y, *] then [s, y] end }
t { case [1, 1, 2]; in [*, a, ^a, *] then a end }
t { case [[1, 2], [3, 4]]; in [*, [3, x], *] then x end }
t { case [{k: 1}, {k: 2}]; in [*, {k: 2} => h, *] then h end }
t { case [1, 2, 3]; in [*, 1, 2, 3, 4, *] then :x else :short end }
t { case 5; in [*, 1, *] then :x else :not_array end }
t { case [1, 2, 3]; in [*, x, *] if x > 1 then x end }
t { r = []; case [5, 6, 7]; in [*, x, *] if (r << x) && x == 7 then r end }

# deconstruct
class Pt
  attr_reader :x, :y
  def initialize(x, y); @x = x; @y = y; end
  def deconstruct; [x, y]; end
end
t { case Pt.new(1, 2); in [a, b] then [a, b] end }
t { case Pt.new(1, 2); in Pt[a, b] then [a, b] end }
t { case Pt.new(1, 2); in Pt(a, b) then [a, b] end }
t { case Pt.new(1, 2); in Pt[a] then a else :no end }
t { case Pt.new(1, 2); in Array then :array else :not_array end }
t { case Pt.new(1, 2); in [*, 2] then :ends2 end }
t { case Pt.new(1, 2); in [*, 2, *] then :has2 end }
t { case Object.new; in [] then :x else :no_deconstruct end }
t { case 5; in [] then :x else :no_deconstruct end }
t { case "str"; in [] then :x else :string end }
t { case nil; in [] then :x else :nil end }
t { case {a: 1}; in [] then :x else :hash end }
t { case [1, 2].each; in [] then :x else :enum end }

# deconstruct is called once per case, and not for a different kind of pattern
$calls = []
class Counting
  def deconstruct; $calls << :dc; [1, 2]; end
  def deconstruct_keys(k); $calls << [:dk, k]; {a: 1}; end
end
t { $calls.clear; case Counting.new; in [3, _] then 1; in [_, 3] then 2; in [1, 2] then 3; end; $calls }
t { $calls.clear; case Counting.new; in {a: 2} then 1; in {a: 1} then 2; end; $calls }
t { $calls.clear; case Counting.new; in [3] then 1; in {a: 1} then 2; end; $calls }
t { $calls.clear; Counting.new => [a, b]; $calls }
t { $calls.clear; (Counting.new in [1, 2]); $calls }
t { $calls.clear; (Counting.new in [3, 4] | [1, 2]); $calls }
t { $calls.clear; case Counting.new; in [1, [2]] then 1 else :no end; $calls }
t { $calls.clear; case [Counting.new]; in [[_, _]] then 1; end; $calls }

# a deconstruct that returns the wrong thing
class BadDc; def deconstruct; 5; end; end
tm { case BadDc.new; in [a] then a end }
class NilDc; def deconstruct; nil; end; end
tm { case NilDc.new; in [a] then a end }
class RespDc; def respond_to_missing?(m, p = false) = m == :deconstruct; def method_missing(m, *a) = m == :deconstruct ? [7] : super; end
t { case RespDc.new; in [a] then a end }

# Struct and Data
S = Struct.new(:a, :b)
t { case S.new(1, 2); in [a, b] then [a, b] end }
t { case S.new(1, 2); in S[a, b] then [a, b] end }
t { case S.new(1, 2); in S(a:, b:) then [a, b] end }
D = Data.define(:p, :q)
t { case D.new(p: 1, q: 2); in {p:, q:} then [p, q] end }
t { case D.new(p: 1, q: 2); in D[p:, q:] then [p, q] end }
t { case D.new(p: 1, q: 2); in [a, b] then :no else :data_has_no_deconstruct end }
