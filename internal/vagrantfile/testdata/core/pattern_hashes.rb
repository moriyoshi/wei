# ruby>=3.0
# Pattern matching: hash patterns and deconstruct_keys.
def h(v)
  case v
  in {} then :empty
  in {name: String => n, age: Integer => a} if a >= 18 then [:adult, n, a]
  in {name: String => n, age: Integer} then [:minor, n]
  in {type: :circle, r:} then [:circle, r]
  in {type: :rect, w:, h:} then [:rect, w * h]
  in {list: [first, *rest]} then [:list, first, rest]
  in {opts: {verbose: true}} then :verbose
  in {a: 1, **nil} then :only_a
  in {a: 1, **rest} then [:a_and, rest]
  in {id:} then [:id, id]
  end
end
t { h({}) }
t { h({name: "Bob", age: 20}) }
t { h({name: "Kid", age: 10}) }
t { h({type: :circle, r: 2}) }
t { h({type: :rect, w: 2, h: 3}) }
t { h({list: [1, 2, 3]}) }
t { h({list: []}) }
t { h({opts: {verbose: true, x: 1}}) }
t { h({a: 1}) }
t { h({a: 1, b: 2, c: 3}) }
t { h({id: 7, other: 1}) }
t { h({"id" => 7}) }
t { h([]) }
t { h(nil) }

# the pattern for the keys does not need all of them
t { case {a: 1, b: 2}; in {a:} then a end }
t { case {a: 1, b: 2}; in {b:, a:} then [a, b] end }
t { case {a: nil}; in {a:} then [:nil_value, a] end }
t { case {a: 1}; in {a: 1 | 2} then :ok end }
t { case {a: 1}; in {a: Integer | Float => n} then n end }
t { case {a: {b: {c: 5}}}; in {a: {b: {c:}}} then c end }
t { case {a: [1, {b: 2}]}; in {a: [_, {b:}]} then b end }
t { case {a: 1}; in {b:} then 1 else :missing end }
t { case {a: 1}; in {a:, b:} then 1 else :missing end }
t { case {"a" => 1}; in {a:} then 1 else :string_key end }
t { case {a: 1}; in {a: String} then 1 else :wrong_type end }
t { case {a: 1, b: 2}; in {a: 1, **rest} then rest end }
t { case {a: 1, b: 2}; in {a: 1, b: 2, **rest} then rest end }
t { case {a: 1}; in {**rest} then rest end }
t { case {a: 1}; in {**nil} then 1 else :not_empty end }
t { case {}; in {**nil} then :empty end }
t { case {a: 1}; in {a: 1, **nil} then :exact end }
t { case {a: 1, b: 2}; in {a: 1, **nil} then :exact else :more end }
t { src = {a: 1, b: 2}; case src; in {a:, **r} then r[:c] = 3; src end }
t { case {a: 1}; in {a: x} then x end }
t { case {a: 1}; in Hash => whole then whole end }
t { case {a: 1}; in {a:} => whole then [a, whole] end }
t { case {a: 1}; in Hash[a:] then a end }
t { case {a: 1}; in Hash(a:) then a end }
t { case 5; in {a:} then 1 else :not_hash end }
t { case [1]; in {a:} then 1 else :array end }
t { case nil; in {a:} then 1 else :nil end }
t { case "s"; in {a:} then 1 else :string end }
t { case {a: 1}; in {a: Integer => a} then a end }
t { x = 5; case {a: 5}; in {a: ^x} then :pinned end }
t { x = 5; case {a: 6}; in {a: ^x} then :pinned else :no end }
t { case {a: 5, b: 5}; in {a:, b: ^a} then :same end }
t { case {a: 5, b: 6}; in {a:, b: ^a} then :same else :diff end }
t { case {a: 1}; in {a: 1} | {b: 2} then :alt end }
t { case {b: 2}; in {a: 1} | {b: 2} then :alt end }
t { case {"k": 1}; in {"k": v} then v end }
t { case {a: 1, "b c": 2}; in {"b c": v} then v end }
t { case {a: false}; in {a: false} then :false_value end }
t { case {a: nil}; in {a: nil} then :nil_value end }

# the keys given to deconstruct_keys
class DK
  def initialize(h); @h = h; end
  def deconstruct_keys(keys); $keys << keys; @h; end
end
$keys = []
t { $keys.clear; case DK.new({a: 1, b: 2}); in {a:, b:} then [a, b] end; $keys }
t { $keys.clear; case DK.new({a: 1, b: 2}); in {a:, **rest} then rest end; $keys }
t { $keys.clear; case DK.new({a: 1, b: 2}); in {a:, **nil} then 1 else :more end; $keys }
t { $keys.clear; case DK.new({a: 1}); in {} then :empty else :not_empty end; $keys }
t { $keys.clear; case DK.new({}); in {} then :empty else :not_empty end; $keys }
t { $keys.clear; case DK.new({a: 1}); in {**rest} then rest end; $keys }
t { $keys.clear; case DK.new({a: 1}); in {a: Integer} then 1 end; $keys }
t { $keys.clear; case DK.new({a: 1}); in {a: 2} then 1; in {a: 1} then 2; end; $keys }
t { $keys.clear; case DK.new({a: 1}); in DK(a:) then a end; $keys }
t { $keys.clear; case DK.new({a: 1}); in {a:, b:} then 1 else :no end; $keys }
t { $keys.clear; DK.new({a: 1}) => {a:}; $keys }
t { $keys.clear; (DK.new({a: 1}) in {a:}); $keys }

# a deconstruct_keys that returns the wrong thing
class BadDk; def deconstruct_keys(k); [1]; end; end
tm { case BadDk.new; in {a:} then a end }
class NilDk; def deconstruct_keys(k); nil; end; end
tm { case NilDk.new; in {a:} then a end }
class NoDk; end
t { case NoDk.new; in {a:} then a else :no_dk end }
t { case NoDk.new; in {} then :empty else :no_dk end }

# Struct and Data
S = Struct.new(:a, :b)
t { case S.new(1, 2); in {a:} then a end }
t { case S.new(1, 2); in {a:, b:, **nil} then [a, b] end }
t { case S.new(1, 2); in {a:, c:} then 1 else :no_c end }
t { case S.new(1, 2); in {a:, **rest} then rest end }
t { case S.new(1, 2); in {} then :empty else :not_empty end }
D = Data.define(:x, :y)
t { case D.new(x: 1, y: 2); in {x:, y:} then [x, y] end }
t { case D.new(x: 1, y: 2); in {x:, **rest} then rest end }
t { case D.new(x: 1, y: 2); in D[x:, y:] then x + y end }
t { case D.new(x: 1, y: 2); in {z:} then 1 else :no_z end }
t { S.new(1, 2).deconstruct_keys([:a, :zz]) }
t { S.new(1, 2).deconstruct_keys([:zz, :a]) }
t { S.new(1, 2).deconstruct_keys([:a, :b, :a]) }
t { S.new(1, 2).deconstruct_keys(nil) }
t { S.new(1, 2).deconstruct_keys(3) }
t { D.new(x: 1, y: 2).deconstruct_keys([:y]) }
t { D.new(x: 1, y: 2).deconstruct_keys(nil) }
t { D.new(x: 1, y: 2).deconstruct }
t { S.new(1, 2).deconstruct }
