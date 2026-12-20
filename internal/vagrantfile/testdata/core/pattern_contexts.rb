# ruby>=3.0
# Pattern matching in the places where code can be: methods, blocks, loops, arguments, assignments.
def first_of(v)
  case v
  in [x, *] then return x
  in {k:} then return k
  end
  :none
end
t { [first_of([1, 2]), first_of({k: 3})] }
t { first_of(5) }

# bindings from inside a block reach the outer variable
t do
  found = nil
  [[1, 2], [3, 4]].each { |v| case v; in [3, y] then found = y; end rescue nil }
  found
end
t do
  outer = :unset
  [{a: 1}].each { |v| v => {a: outer} }
  outer
end
t do
  inner_only = [5].map { |v| case v; in Integer => n then n * 2; end }
  inner_only
end
t do
  z = 0
  [1, 2, 3].each { |v| case v; in 1 | 3 => odd then z += odd; in even then z -= even; end }
  z
end
t do
  l = ->(v) { case v; in [a, b] then a + b; in a then a; end }
  [l.([1, 2]), l.(7)]
end
t do
  pr = proc { |v| v in [Integer, Integer] }
  [pr.([1, 2]), pr.(5)]
end
t do
  m = 0
  3.times { |i| (i in 1..2) && m += 1 }
  m
end
t do
  out = []
  [[1, [2, [3]]]].each { |a, (b, (c))| case [a, b, c]; in [Integer => x, Integer => y, Integer => z] then out << x + y + z; end }
  out
end
# the same name in an outer scope and a block parameter
t { x = 1; [10].each { |v| case v; in Integer => x then x; end }; x }

# loops and control flow in the body
t do
  r = []
  i = 0
  while i < 5
    i += 1
    case i
    in 2 then next
    in 4 then break
    in n then r << n
    end
  end
  r
end
t do
  [1, 2, 3, 4].each do |v|
    case v
    in 3 then break v * 10
    else nil
    end
  end
end
t do
  [1, 2, 3].map { |v| case v; in 2 then next :two; in n then n; end }
end
t do
  r = []
  for v in [1, "a", :b]
    case v
    in Integer then r << :i
    in String then r << :s
    in Symbol then r << :y
    end
  end
  r
end
t do
  def early(v)
    case v
    in Integer then return :int
    in String then :str
    end
  end
  [early(1), early("s")]
end
t do
  r = []
  begin
    case 5
    in String then 1
    end
  rescue NoMatchingPatternError => e
    r << :rescued
  ensure
    r << :ensured
  end
  r
end
t do
  begin
    case 5; in Integer then raise "boom"; end
  rescue => e
    e.message
  end
end
t do
  c = 0
  begin
    c += 1
    case c; in 3 then :done; else raise "again"; end
  rescue
    retry
  end
  c
end
t { case 1; in Integer then [1, 2].each { |v| break v + 10 } end }
t { case 1; in Integer then catch(:x) { throw :x, 5 } end }

# in expressions that give a value
t { x = case 5; in Integer then :a; end; x }
t { x = (5 in Integer); x }
t { x = 5 in Integer; x }
t { a = [1, 2]; b = (a in [_, _]) ? :two : :other; b }
t { h = {}; h[:k] = case 1; in Integer then :v; end; h }
t { h = {k: case 1; in Integer then :v; end}; h }
t { a = [case 1; in Integer then :v; end, 2]; a }
t { x = 1; x += case 2; in Integer then 10; end; x }
t { x = nil; x ||= case 2; in Integer then 10; end; x }
t { (case 2; in Integer then 10; end).succ }
t { case 2; in Integer then 10; end.succ }
t { [1, 2].map { |v| case v; in 1 then :one; in 2 then :two; end }.join(",") }
t { "a" + case 1; in Integer then "b"; end + "c" }
t { "#{case 1; in Integer then "x#{case 2; in Integer then 'y'; end}z"; end}" }
t { [*[1], *(case 1; in Integer then [2, 3]; end), 4] }
t { {**{a: 1}, **(case 1; in Integer then {b: 2}; end)} }
t { x = [1, 2, 3]; x[case 1; in Integer then 0; end] }
t { x = [0, 0, 0]; x[case 1; in Integer then 1; end] = 9; x }
t { case 1; in Integer then 2; end + 3 }
t { -(case 1; in Integer then 2; end) }
t { !(case 1; in Integer then true; end) }
t { (case 1; in Integer then true; end) ? :y : :n }
t { (case 1; in Integer then true; end) && (case 2; in Integer then :both; end) }
t { puts case 1; in Integer then "printed"; end }
t { 3.times.map { |i| case i; in 0 then :zero; in 1 then :one; else :many; end } }
t { def m1(a, b = case 1; in Integer then 5; end) = [a, b]; m1(0) }
t { m2 = ->(a, b = (a in Integer)) { b }; [m2.(1), m2.("s")] }
t { def m3(x) = (x in Integer | Float); [m3(1), m3(2.5), m3("a")] }
t { def m4(x) = x in Integer; m4(1) }

# nested case/in, and a pattern in the guard
t { case [1, 2]; in [a, b] then (case a; in 1 then (case b; in 2 then :inner; end); end); end }
t { case 5; in Integer => n if (case n; in 5 then true; end) then :guard_ok end }
t { case 5; in Integer => n if (n in 1..9) then :range end }
t { case {a: 1}; in {a:} if a in Integer then :int end }

# patterns across lines and with comments
t do
  case {name: "x", roles: [:admin, :dev]}
  in {
    name: String => name,  # the name
    roles: [*, :admin, *]
  }
    [name, :admin]
  end
end
t do
  case [1,
        2]
  in [
    Integer => a,
    Integer => b
  ] then a + b
  end
end
t do
  v = 5
  case v
  in
    Integer | Float => n
    n * 2
  end
end

# heredocs and strings in patterns
t { case "abc"; in "abc" then :lit; end }
t { x = 5; case "5"; in ^(x.to_s) then :pinned_str; end }
t { case :"a b"; in :"a b" then :sym; end }
t { case 1; in 1 then <<~H; end }
  heredoc body
H

# several variables, shadowing
t { a = 1; case [2]; in [a] then a; end }
t { a = 1; case [2]; in [a] then nil; end; a }
t { case [1, [2, [3, [4]]]]; in [a, [b, [c, [d]]]] then [a, b, c, d]; end }
t { case {a: {b: {c: {d: 1}}}}; in {a: {b: {c: {d:}}}} then d; end }

# case/in inside a method with a block and a default argument that is a pattern
class Router
  def route(req)
    case req
    in {method: "GET", path: "/"} then :index
    in {method: "GET", path: %r{\A/users/(\d+)\z}} then :user
    in {method: "POST", body: {name: String => name}} then [:create, name]
    in {method:} then [:other, method]
    end
  end
end
t { r = Router.new; [r.route({method: "GET", path: "/"}), r.route({method: "GET", path: "/users/5"}), r.route({method: "POST", body: {name: "n"}}), r.route({method: "DELETE"})] }
